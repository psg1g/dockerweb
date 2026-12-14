// Файл archive.go — безопасная подготовка загруженного проекта к отправке на сервер.
//
// Что бы пользователь ни загрузил (.zip, .tar, .tar.gz/.tgz или одиночный Dockerfile /
// docker-compose.yml), мы НЕ передаём это на сервер как есть. Содержимое читается здесь,
// проверяется и пересобирается в «чистый» tar:
//   - имена с «..» и абсолютные пути отклоняются (защита от записи за пределы папки);
//   - символические ссылки, устройства и прочие особые файлы пропускаются;
//   - права файлов упрощаются (без setuid и т. п.);
//   - если все файлы лежат внутри одной папки (типично для архива с GitHub), она «снимается»;
//   - общий размер после распаковки ограничен (защита от zip-бомб).
//
// На сервере нужна только команда tar.
package deploy

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"strings"
	"time"
)

const maxEntries = 20000 // защита от архивов с миллионами мелких файлов

// ErrArchive — архив не прошёл проверку (формат, пути, размер).
var ErrArchive = errors.New("некорректный архив")

// archiveErr — создаёт ошибку «с проблемой в архиве», чтобы вызывающий код мог отличить её от прочих (errors.Is(err, ErrArchive)).
func archiveErr(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrArchive, fmt.Sprintf(format, a...))
}

// Plan — проверенный план отправки: результат первого прохода по архиву.
type Plan struct {
	Files, Dirs, Skipped int    // сколько файлов и папок будет отправлено, сколько особых файлов пропущено
	Bytes                int64  // суммарный размер содержимого файлов
	Prefix               string // «снятая» общая папка (пусто, если не снималась)

	filename string
	data     []byte
	maxTotal int64
}

// single — имена одиночных файлов, которые можно загрузить без архива.
var single = map[string]string{
	"dockerfile":          "Dockerfile",
	"docker-compose.yml":  "docker-compose.yml",
	"docker-compose.yaml": "docker-compose.yaml",
	"compose.yml":         "compose.yml",
	"compose.yaml":        "compose.yaml",
}

// entry — одна запись архива, приведённая к общему виду.
type entry struct {
	name string // уже очищено
	dir  bool
	mode fs.FileMode
	size int64
	open func() (io.ReadCloser, error)
}

// cleanName очищает путь внутри архива; ok=false для корня («.» или пусто).
func cleanName(raw string) (name string, ok bool, err error) {
	if strings.ContainsRune(raw, 0) {
		return "", false, archiveErr("имя файла содержит нулевой байт")
	}
	raw = strings.ReplaceAll(raw, `\`, "/") // zip, созданные в Windows
	for _, part := range strings.Split(raw, "/") {
		if part == ".." {
			return "", false, archiveErr("путь %q выходит за пределы папки проекта", raw)
		}
	}
	name = strings.TrimPrefix(path.Clean("/"+raw), "/")
	if name == "" {
		return "", false, nil
	}
	if len(name) > 400 {
		return "", false, archiveErr("слишком длинный путь %q", name[:40]+"…")
	}
	return name, true, nil
}

// entries перечисляет записи архива (zip читается из памяти, tar — последовательно).
// Для tar open() можно вызывать только в момент обхода — поэтому обход идёт через walk.
func walk(filename string, data []byte, fn func(e entry, r io.Reader) error) (skipped int, err error) {
	base := strings.ToLower(path.Base(strings.ReplaceAll(filename, `\`, "/")))
	switch {
	case strings.HasSuffix(base, ".zip"):
		zr, zerr := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if zerr != nil {
			return 0, archiveErr("не удалось прочитать zip: %v", zerr)
		}
		for _, f := range zr.File {
			mode := f.Mode()
			if !mode.IsDir() && !mode.IsRegular() {
				skipped++ // symlink и т. п.
				continue
			}
			name, ok, cerr := cleanName(f.Name)
			if cerr != nil {
				return skipped, cerr
			}
			if !ok {
				continue
			}
			rc, oerr := f.Open()
			if oerr != nil {
				return skipped, archiveErr("не удалось прочитать %q: %v", name, oerr)
			}
			e := entry{name: name, dir: mode.IsDir(), mode: mode, size: int64(f.UncompressedSize64)}
			ferr := fn(e, rc)
			_ = rc.Close()
			if ferr != nil {
				return skipped, ferr
			}
		}
		return skipped, nil

	case strings.HasSuffix(base, ".tar.gz") || strings.HasSuffix(base, ".tgz") || strings.HasSuffix(base, ".tar"):
		var src io.Reader = bytes.NewReader(data)
		if !strings.HasSuffix(base, ".tar") {
			gz, gerr := gzip.NewReader(src)
			if gerr != nil {
				return 0, archiveErr("не удалось прочитать gzip: %v", gerr)
			}
			defer gz.Close()
			src = gz
		}
		tr := tar.NewReader(src)
		for {
			h, terr := tr.Next()
			if terr == io.EOF {
				return skipped, nil
			}
			if terr != nil {
				return skipped, archiveErr("не удалось прочитать tar: %v", terr)
			}
			if h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeDir {
				if h.Typeflag != tar.TypeXGlobalHeader { // служебная запись git archive — не считаем
					skipped++
				}
				continue
			}
			name, ok, cerr := cleanName(h.Name)
			if cerr != nil {
				return skipped, cerr
			}
			if !ok {
				continue
			}
			e := entry{name: name, dir: h.Typeflag == tar.TypeDir, mode: fs.FileMode(h.Mode), size: h.Size}
			if ferr := fn(e, tr); ferr != nil {
				return skipped, ferr
			}
		}

	default:
		canon, ok := single[base]
		if !ok {
			return 0, archiveErr("неподдерживаемый файл %q: нужен .zip, .tar, .tar.gz, .tgz, Dockerfile или docker-compose.yml", filename)
		}
		e := entry{name: canon, mode: 0o644, size: int64(len(data))}
		return 0, fn(e, bytes.NewReader(data))
	}
}

// Prepare — первый проход: проверяет архив, считает размеры и определяет, какую общую папку снять.
// maxTotal — предел суммарного размера файлов после распаковки.
func Prepare(filename string, data []byte, maxTotal int64) (*Plan, error) {
	p := &Plan{filename: filename, data: data, maxTotal: maxTotal}
	tops := map[string]bool{}
	topFile := false // есть файл прямо в корне — снимать папку нельзя
	n := 0
	skipped, err := walk(filename, data, func(e entry, _ io.Reader) error {
		if n++; n > maxEntries {
			return archiveErr("слишком много файлов (больше %d)", maxEntries)
		}
		first, _, nested := strings.Cut(e.name, "/")
		tops[first] = true
		if !nested && !e.dir {
			topFile = true
		}
		if e.dir {
			p.Dirs++
			return nil
		}
		p.Files++
		if p.Bytes += e.size; p.Bytes > maxTotal {
			return archiveErr("после распаковки больше %d МБ", maxTotal>>20)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	p.Skipped = skipped
	if p.Files == 0 {
		return nil, archiveErr("в архиве нет файлов")
	}
	if len(tops) == 1 && !topFile {
		for t := range tops {
			p.Prefix = t
		}
	}
	return p, nil
}

// WriteTar — второй проход: пишет чистый tar в w. Реальный объём считается по факту чтения,
// поэтому архив, заявивший малый размер, но распаковывающийся в огромный, будет остановлен.
func (p *Plan) WriteTar(w io.Writer) error {
	tw := tar.NewWriter(w)
	var total int64
	_, err := walk(p.filename, p.data, func(e entry, r io.Reader) error {
		name := e.name
		if p.Prefix != "" {
			if name == p.Prefix {
				return nil // сама снимаемая папка
			}
			name = strings.TrimPrefix(name, p.Prefix+"/")
		}
		h := &tar.Header{Name: name, ModTime: time.Unix(0, 0)}
		if e.dir {
			h.Typeflag, h.Name, h.Mode = tar.TypeDir, name+"/", 0o755
			return tw.WriteHeader(h)
		}
		h.Typeflag, h.Size, h.Mode = tar.TypeReg, e.size, 0o644
		if e.mode&0o111 != 0 { // исполняемый файл (скрипты запуска) остаётся исполняемым
			h.Mode = 0o755
		}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		n, err := io.Copy(tw, io.LimitReader(r, e.size+1))
		if err != nil {
			return archiveErr("ошибка чтения %q: %v", e.name, err)
		}
		if n != e.size {
			return archiveErr("размер файла %q не совпадает с заявленным", e.name)
		}
		if total += n; total > p.maxTotal {
			return archiveErr("после распаковки больше %d МБ", p.maxTotal>>20)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return tw.Close()
}

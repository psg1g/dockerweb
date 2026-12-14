package api

// Файл deploy.go — HTTP-обработчик «Развернуть»: принимает проект (файл или git-адрес),
// запускает развёртывание на сервере и в реальном времени отдаёт ход выполнения.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/psg1g/dockerweb/backend/internal/deploy"
	"github.com/psg1g/dockerweb/backend/internal/sshpool"
	"github.com/psg1g/dockerweb/backend/internal/validate"
)

// deployMaxBytes — предел размера загружаемого проекта (DEPLOY_MAX_MB, по умолчанию 50).
func (s *Server) deployMaxBytes() int64 {
	mb := s.cfg.DeployMaxMB
	if mb < 1 {
		mb = 50
	}
	return int64(mb) << 20
}

// flushWriter отправляет клиенту каждую порцию вывода сразу, не накапливая в буфере.
type flushWriter struct {
	w     http.ResponseWriter
	fl    http.Flusher
	touch func()
}

// Write передаёт порцию вывода в ответ и сразу отправляет её браузеру (Flush), поэтому ход развёртывания виден в реальном времени.
func (f flushWriter) Write(p []byte) (int, error) {
	n, err := f.w.Write(p)
	f.fl.Flush()
	f.touch() // длинная сборка — тоже активность, соединение не должно закрыться по простою
	return n, err
}

// lines разбивает многострочное поле формы на непустые строки.
func lines(v string) []string {
	var out []string
	for _, l := range strings.Split(v, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// handleDeploy — POST /api/deploy (multipart/form-data).
// Поля: name, source=upload|git, file | gitUrl + gitBranch, ports, env, volumes (по строке),
// restart, replace.
// Ответ — поток текста: строки хода выполнения; последняя строка — «::result {json}»
// или «::error сообщение». Ошибки проверки данных приходят обычным JSON с кодом 400.
func (s *Server) handleDeploy(w http.ResponseWriter, r *http.Request, c *sshpool.Conn) {
	// max — предельный размер загружаемого проекта в байтах (DEPLOY_MAX_MB).
	max := s.deployMaxBytes()
	timeout := s.cfg.DeployTimeout
	if timeout <= 0 {
		timeout = 15 * time.Minute
	}
	// Загрузка большого файла может идти дольше обычного лимита чтения запроса сервера.
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(timeout))

	// Читаем форму: до 8 МБ держим в памяти, остальное Go сохраняет во временных файлах на диске, поэтому большой проект не занимает всю память.
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeError(w, http.StatusRequestEntityTooLarge, "too_large", fmt.Sprintf("Проект больше %d МБ.", max>>20), nil)
			return
		}
		s.fail(w, fmt.Errorf("%w: не удалось прочитать форму загрузки", validate.ErrInvalid))
		return
	}
	// По завершении удаляем временные файлы загрузки.
	defer r.MultipartForm.RemoveAll()

	// Собираем запрос на развёртывание из полей формы; многострочные поля разбиваются на списки.
	req := deploy.Request{
		Name:      strings.TrimSpace(r.FormValue("name")),
		GitURL:    strings.TrimSpace(r.FormValue("gitUrl")),
		GitBranch: strings.TrimSpace(r.FormValue("gitBranch")),
		Ports:     lines(r.FormValue("ports")),
		Env:       lines(r.FormValue("env")),
		Volumes:   lines(r.FormValue("volumes")),
		Restart:   r.FormValue("restart"),
		Replace:   r.FormValue("replace") == "true",
	}
	// Источник «файл»: читаем загруженный архив (git-поля при этом игнорируем).
	if r.FormValue("source") != "git" {
		req.GitURL, req.GitBranch = "", ""
		f, hdr, err := r.FormFile("file")
		if err != nil {
			s.fail(w, fmt.Errorf("%w: выберите файл проекта (.zip, .tar.gz, Dockerfile, docker-compose.yml)", validate.ErrInvalid))
			return
		}
		defer f.Close()
		// Читаем не больше max+1 байт: лишний байт позволяет понять, что файл превысил лимит, не загружая его целиком.
		data, err := io.ReadAll(io.LimitReader(f, max+1))
		if err != nil || int64(len(data)) > max {
			writeError(w, http.StatusRequestEntityTooLarge, "too_large", fmt.Sprintf("Проект больше %d МБ.", max>>20), nil)
			return
		}
		// После распаковки допускаем до 3× от лимита загрузки (сжатые архивы меньше содержимого).
		plan, err := deploy.Prepare(hdr.Filename, data, 3*max)
		if err != nil {
			s.fail(w, fmt.Errorf("%w: %v", validate.ErrInvalid, err))
			return
		}
		req.Archive = plan
	}
	// Проверяем имя, адрес git, порты, переменные и тома теми же правилами, что и при обычном запуске контейнера.
	if err := deploy.Validate(req); err != nil {
		s.fail(w, err)
		return
	}

	// Два развёртывания с одним именем на одном сервере одновременно запускать нельзя:
	// они писали бы в одну и ту же папку.
	key := serverKey(c) + "|" + req.Name
	if _, busy := s.deploying.LoadOrStore(key, struct{}{}); busy {
		writeError(w, http.StatusConflict, "deploy_in_progress", "Развёртывание с таким именем уже выполняется.", nil)
		return
	}
	defer s.deploying.Delete(key)

	// Для потока нужен Flusher — он отправляет данные браузеру сразу, не накапливая в буфере.
	fl, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "internal", "Потоковая передача не поддерживается.", nil)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	// Просим прокси (nginx) не буферизовать ответ, иначе браузер увидит ход выполнения только в конце.
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	out := flushWriter{w: w, fl: fl, touch: c.Touch}

	ctx, cancel := contextWithTimeout(r, timeout)
	defer cancel()
	// Основная работа: загрузка проекта, сборка и запуск; вывод команд сразу уходит в поток out.
	res, err := deploy.Run(ctx, c, req, out)
	object := req.Name
	if res.Mode != "" {
		object += " (" + res.Mode + ")"
	}
	// Записываем развёртывание в журнал (с типом проекта), независимо от успеха.
	s.record(c, "deploy", object, err)
	if err != nil {
		// Итоговая строка для интерфейса: «::error текст» или «::result {json}»; переводы строк из ошибки убираем, чтобы строка не разорвалась.
		fmt.Fprintf(out, "::error %s\n", strings.ReplaceAll(err.Error(), "\n", " "))
		return
	}
	b, _ := json.Marshal(res)
	fmt.Fprintf(out, "::result %s\n", b)
}

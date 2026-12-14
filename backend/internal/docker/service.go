// Пакет docker выполняет команды docker CLI на удалённом сервере через SSH
// и превращает их вывод в структуры. Docker API по сети не используется:
// на сервере достаточно SSH и установленного Docker.
package docker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/psg1g/dockerweb/backend/internal/shellquote"
	"github.com/psg1g/dockerweb/backend/internal/sshpool"
	"github.com/psg1g/dockerweb/backend/internal/validate"
)

// Runner — то, что нужно сервису от SSH-соединения (его реализует *sshpool.Conn).
type Runner interface {
	Exec(ctx context.Context, cmd string) (sshpool.ExecResult, error)
	Stream(ctx context.Context, cmd string, w io.Writer) error
}

// Service — операции над Docker на одном сервере.
type Service struct{ r Runner }

// New создаёт сервис поверх соединения.
func New(r Runner) *Service { return &Service{r: r} }

// ErrKind — тип ошибки выполнения docker-команды.
type ErrKind int

const (
	KindOther ErrKind = iota
	KindNotInstalled
	KindPermission
	KindNotFound
	KindConflict
)

// CommandError — docker завершился с ненулевым кодом.
type CommandError struct {
	Kind     ErrKind
	ExitCode int
	Stderr   string
}

// Error возвращает текст ошибки docker (stderr); если он пуст — сообщение с кодом выхода.
func (e *CommandError) Error() string {
	if e.Stderr == "" {
		return "docker exited with code " + strconv.Itoa(e.ExitCode)
	}
	return e.Stderr
}

// classify определяет тип ошибки по коду выхода и тексту stderr.
func classify(code int, stderr string) ErrKind {
	s := strings.ToLower(stderr)
	switch {
	case code == 127 || strings.Contains(s, "command not found") || strings.Contains(s, "docker: not found"):
		return KindNotInstalled
	case strings.Contains(s, "permission denied"):
		return KindPermission
	case strings.Contains(s, "no such container"), strings.Contains(s, "no such image"),
		strings.Contains(s, "no such volume"), strings.Contains(s, "no such object"):
		return KindNotFound
	case strings.Contains(s, "conflict"), strings.Contains(s, "is in use"),
		strings.Contains(s, "is already in use"), strings.Contains(s, "cannot remove a running container"):
		return KindConflict
	}
	return KindOther
}

// cmd собирает строку команды: каждый аргумент экранируется.
func cmd(args ...string) string { return "docker " + shellquote.Join(args...) }

// run выполняет команду и возвращает stdout; ненулевой код → *CommandError.
func (s *Service) run(ctx context.Context, args ...string) (string, error) {
	res, err := s.r.Exec(ctx, cmd(args...))
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		msg := strings.TrimSpace(res.Stderr)
		return "", &CommandError{Kind: classify(res.ExitCode, msg), ExitCode: res.ExitCode, Stderr: msg}
	}
	return res.Stdout, nil
}

// AsCommandError извлекает *CommandError из цепочки ошибок.
func AsCommandError(err error) (*CommandError, bool) {
	var ce *CommandError
	if errors.As(err, &ce) {
		return ce, true
	}
	return nil, false
}

// ---------- Сервер ----------

// Overview — сводка по серверу.
func (s *Service) Overview(ctx context.Context) (*Overview, error) {
	out, err := s.run(ctx, "info", "--format", "{{json .}}")
	if err != nil {
		return nil, err
	}
	ov, err := parseInfo(out)
	if err != nil {
		return nil, err
	}
	// docker system df может быть недоступен на старых версиях — это не критично.
	if df, err := s.run(ctx, "system", "df", "--format", "{{json .}}"); err == nil {
		ov.Disk = parseDF(df)
	}
	return ov, nil
}

// ServerVersion возвращает версию Docker Engine; используется как проверка,
// что docker установлен и доступен пользователю.
func (s *Service) ServerVersion(ctx context.Context) (string, error) {
	out, err := s.run(ctx, "version", "--format", "{{.Server.Version}}")
	return strings.TrimSpace(out), err
}

// ---------- Контейнеры ----------

// ListContainers возвращает все контейнеры, включая остановленные.
func (s *Service) ListContainers(ctx context.Context) ([]Container, error) {
	out, err := s.run(ctx, "ps", "-a", "--no-trunc", "--format", "{{json .}}")
	if err != nil {
		return nil, err
	}
	return parseContainers(out)
}

// ContainerAction выполняет start, stop, restart, pause или unpause.
func (s *Service) ContainerAction(ctx context.Context, action, ref string) error {
	switch action {
	case "start", "stop", "restart", "pause", "unpause":
	default:
		return fmt.Errorf("%w: неизвестное действие %q", validate.ErrInvalid, action)
	}
	if err := validate.ContainerRef(ref); err != nil {
		return err
	}
	_, err := s.run(ctx, action, ref)
	return err
}

// RemoveContainer удаляет контейнер (force — даже запущенный).
func (s *Service) RemoveContainer(ctx context.Context, ref string, force bool) error {
	if err := validate.ContainerRef(ref); err != nil {
		return err
	}
	args := []string{"rm"}
	if force {
		args = append(args, "-f")
	}
	_, err := s.run(ctx, append(args, ref)...)
	return err
}

// InspectContainer возвращает сырой JSON docker inspect (первый элемент массива).
func (s *Service) InspectContainer(ctx context.Context, ref string) ([]byte, error) {
	if err := validate.ContainerRef(ref); err != nil {
		return nil, err
	}
	out, err := s.run(ctx, "inspect", "--type", "container", ref)
	if err != nil {
		return nil, err
	}
	return firstJSONElement(out)
}

// clampTail — ограничивает число запрашиваемых строк логов: по умолчанию 200, не больше 5000, чтобы не перегрузить соединение и браузер.
func clampTail(tail int) int {
	switch {
	case tail <= 0:
		return 200
	case tail > 5000:
		return 5000
	}
	return tail
}

// Logs возвращает последние tail строк журнала контейнера (stdout и stderr вместе).
func (s *Service) Logs(ctx context.Context, ref string, tail int) (string, error) {
	if err := validate.ContainerRef(ref); err != nil {
		return "", err
	}
	// 2>&1 — выполняется на сервере: docker logs пишет stderr контейнера в stderr.
	command := cmd("logs", "--tail", strconv.Itoa(clampTail(tail)), "--timestamps", ref) + " 2>&1"
	res, err := s.r.Exec(ctx, command)
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		msg := strings.TrimSpace(res.Stdout + res.Stderr)
		return "", &CommandError{Kind: classify(res.ExitCode, msg), ExitCode: res.ExitCode, Stderr: msg}
	}
	return res.Stdout, nil
}

// StreamLogs отдаёт журнал в реальном времени (docker logs -f) в w, пока не отменён ctx.
func (s *Service) StreamLogs(ctx context.Context, ref string, tail int, w io.Writer) error {
	if err := validate.ContainerRef(ref); err != nil {
		return err
	}
	command := cmd("logs", "-f", "--tail", strconv.Itoa(clampTail(tail)), "--timestamps", ref) + " 2>&1"
	return s.r.Stream(ctx, command, w)
}

// Stats возвращает разовый снимок нагрузки контейнера.
func (s *Service) Stats(ctx context.Context, ref string) (*Stats, error) {
	if err := validate.ContainerRef(ref); err != nil {
		return nil, err
	}
	out, err := s.run(ctx, "stats", "--no-stream", "--format", "{{json .}}", ref)
	if err != nil {
		return nil, err
	}
	return parseStats(out)
}

// RunOptions — параметры создания и запуска контейнера.
type RunOptions struct {
	Image   string   `json:"image"`
	Name    string   `json:"name"`
	Ports   []string `json:"ports"`   // "8080:80" или "8080:80/tcp"
	Env     []string `json:"env"`     // "KEY=VALUE"
	Volumes []string `json:"volumes"` // "имя:/путь[:ro]"
	Restart string   `json:"restart"` // no | always | unless-stopped | on-failure
}

// RunContainer выполняет docker run -d и возвращает идентификатор контейнера.
func (s *Service) RunContainer(ctx context.Context, o RunOptions) (string, error) {
	if err := validate.ImageRef(o.Image); err != nil {
		return "", err
	}
	args := []string{"run", "-d"}
	if o.Name != "" {
		if err := validate.ContainerRef(o.Name); err != nil {
			return "", err
		}
		args = append(args, "--name", o.Name)
	}
	if err := validate.RestartPolicy(o.Restart); err != nil {
		return "", err
	}
	if o.Restart != "" {
		args = append(args, "--restart", o.Restart)
	}
	for _, p := range o.Ports {
		if err := validate.PortMapping(p); err != nil {
			return "", err
		}
		args = append(args, "-p", p)
	}
	for _, e := range o.Env {
		if err := validate.EnvVar(e); err != nil {
			return "", err
		}
		args = append(args, "-e", e)
	}
	for _, v := range o.Volumes {
		if err := validate.VolumeMount(v); err != nil {
			return "", err
		}
		args = append(args, "-v", v)
	}
	args = append(args, o.Image)
	out, err := s.run(ctx, args...)
	return strings.TrimSpace(out), err
}

// ---------- Образы ----------

// ListImages возвращает образы сервера.
func (s *Service) ListImages(ctx context.Context) ([]Image, error) {
	out, err := s.run(ctx, "images", "--no-trunc", "--format", "{{json .}}")
	if err != nil {
		return nil, err
	}
	return parseImages(out)
}

// PullImage скачивает образ; вывод docker pull возвращается как текст.
// SearchImages ищет образы в реестре командой `docker search` (выполняется на сервере,
// поэтому ему нужен доступ в интернет). limit ограничен 1..50.
func (s *Service) SearchImages(ctx context.Context, term string, limit int) ([]ImageSearchResult, error) {
	term = strings.TrimSpace(term)
	if err := validate.SearchTerm(term); err != nil {
		return nil, err
	}
	if limit < 1 || limit > 50 {
		limit = 25
	}
	out, err := s.run(ctx, "search", "--limit", strconv.Itoa(limit), "--format", "{{json .}}", term)
	if err != nil {
		return nil, err
	}
	return parseImageSearch(out)
}

// PullImage загружает образ из реестра (docker pull); имя образа предварительно проверяется.
func (s *Service) PullImage(ctx context.Context, ref string) (string, error) {
	if err := validate.ImageRef(ref); err != nil {
		return "", err
	}
	return s.run(ctx, "pull", ref)
}

// RemoveImage удаляет образ.
func (s *Service) RemoveImage(ctx context.Context, ref string, force bool) error {
	if err := validate.ImageRef(ref); err != nil {
		return err
	}
	args := []string{"rmi"}
	if force {
		args = append(args, "-f")
	}
	_, err := s.run(ctx, append(args, ref)...)
	return err
}

// PruneImages удаляет неиспользуемые образы (all — и не только «висячие»).
func (s *Service) PruneImages(ctx context.Context, all bool) (string, error) {
	args := []string{"image", "prune", "-f"}
	if all {
		args = append(args, "-a")
	}
	return s.run(ctx, args...)
}

// ---------- Тома ----------

// ListVolumes возвращает тома и контейнеры, которые их используют.
func (s *Service) ListVolumes(ctx context.Context) ([]Volume, error) {
	out, err := s.run(ctx, "volume", "ls", "--format", "{{json .}}")
	if err != nil {
		return nil, err
	}
	vols, err := parseVolumes(out)
	if err != nil {
		return nil, err
	}
	// Какие контейнеры используют какие тома: один запрос на все.
	ps, err := s.run(ctx, "ps", "-a", "--format", `{{.Names}}|{{.Mounts}}`)
	if err == nil {
		usage := parseVolumeUsage(ps)
		for i := range vols {
			vols[i].UsedBy = usage[vols[i].Name]
		}
	}
	return vols, nil
}

// CreateVolume создаёт именованный том.
func (s *Service) CreateVolume(ctx context.Context, name string) error {
	if err := validate.VolumeName(name); err != nil {
		return err
	}
	_, err := s.run(ctx, "volume", "create", name)
	return err
}

// RemoveVolume удаляет том (docker откажет, если том используется).
func (s *Service) RemoveVolume(ctx context.Context, name string, force bool) error {
	if err := validate.VolumeName(name); err != nil {
		return err
	}
	args := []string{"volume", "rm"}
	if force {
		args = append(args, "-f")
	}
	_, err := s.run(ctx, append(args, name)...)
	return err
}

// PruneVolumes удаляет неиспользуемые тома.
func (s *Service) PruneVolumes(ctx context.Context) (string, error) {
	return s.run(ctx, "volume", "prune", "-f")
}

// trimLines — вспомогательная функция: непустые строки вывода.
func trimLines(s string) []string {
	var out []string
	for _, l := range bytes.Split([]byte(s), []byte("\n")) {
		if t := strings.TrimSpace(string(l)); t != "" {
			out = append(out, t)
		}
	}
	return out
}

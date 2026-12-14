// Пакет deploy — «развернуть проект одной кнопкой».
//
// Что происходит (аналог ручной цепочки scp/ssh/docker):
//  1. Узнаём домашнюю папку на сервере и готовим чистую папку ~/dockerweb-deploy/<имя>.
//  2. Кладём туда проект: либо отправляем проверенный архив по SSH (tar через stdin —
//     то же, что делает scp, но без лишних зависимостей), либо делаем git clone на сервере.
//  3. Определяем тип проекта: есть docker-compose.yml → docker compose up -d --build,
//     иначе есть Dockerfile → docker build + docker run.
//  4. Весь вывод команд построчно пишем в log, чтобы пользователь видел ход сборки.
package deploy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/psg1g/dockerweb/backend/internal/docker"
	"github.com/psg1g/dockerweb/backend/internal/shellquote"
	"github.com/psg1g/dockerweb/backend/internal/sshpool"
	"github.com/psg1g/dockerweb/backend/internal/validate"
)

// Runner — то, что нужно развёртыванию от SSH-соединения.
type Runner interface {
	docker.Runner
	Run(ctx context.Context, cmd string, stdin io.Reader, out io.Writer) (int, error)
}

// Request — параметры развёртывания.
type Request struct {
	Name      string // имя: контейнер, тег образа, проект compose, папка на сервере
	GitURL    string // если задан — источник git; иначе используется Archive
	GitBranch string
	Archive   *Plan // проверенный архив (источник «загрузка с компьютера»)

	// Параметры запуска (только для проектов с Dockerfile; для compose задаются в yml).
	Ports, Env, Volumes []string
	Restart             string
	Replace             bool // перед запуском удалить существующий контейнер с этим именем
}

// Result — итог развёртывания.
type Result struct {
	Mode      string `json:"mode"`      // "dockerfile" или "compose"
	Container string `json:"container"` // имя контейнера (для compose — имя проекта)
	ID        string `json:"id,omitempty"`
	Dir       string `json:"dir"` // папка проекта на сервере
}

// Validate проверяет запрос до начала работы: ошибки возвращаются обычным ответом 400,
// а не посреди потока.
func Validate(r Request) error {
	if err := validate.DeployName(r.Name); err != nil {
		return err
	}
	switch {
	case r.GitURL != "":
		if err := validate.GitURL(r.GitURL); err != nil {
			return err
		}
		if r.GitBranch != "" {
			if err := validate.GitBranch(r.GitBranch); err != nil {
				return err
			}
		}
	case r.Archive == nil:
		return fmt.Errorf("%w: выберите файл проекта или укажите адрес git-репозитория", validate.ErrInvalid)
	}
	if err := validate.RestartPolicy(r.Restart); err != nil {
		return err
	}
	for _, p := range r.Ports {
		if err := validate.PortMapping(p); err != nil {
			return err
		}
	}
	for _, e := range r.Env {
		if err := validate.EnvVar(e); err != nil {
			return err
		}
	}
	for _, v := range r.Volumes {
		if err := validate.VolumeMount(v); err != nil {
			return err
		}
	}
	return nil
}

var reHome = regexp.MustCompile(`^/[A-Za-z0-9_./-]{1,200}$`)

// Run выполняет развёртывание. Ход работы пишется в log.
func Run(ctx context.Context, r Runner, req Request, log io.Writer) (Result, error) {
	if err := Validate(req); err != nil {
		return Result{}, err
	}
	say := func(format string, a ...any) { fmt.Fprintf(log, format+"\n", a...) }
	res := Result{Container: req.Name}

	// 1. Папка на сервере. Имя уже проверено регулярным выражением, а HOME — тоже,
	// поэтому в команды попадает только безопасная строка (и всё равно берётся в кавычки).
	say("▶ Подготовка папки на сервере")
	out, err := r.Exec(ctx, `printf %s "$HOME"`)
	if err != nil {
		return res, err
	}
	home := strings.TrimSpace(out.Stdout)
	if out.ExitCode != 0 || !reHome.MatchString(home) {
		return res, errors.New("не удалось определить домашнюю папку на сервере")
	}
	parent := home + "/dockerweb-deploy"
	dir := parent + "/" + req.Name
	res.Dir = dir
	if err := step(ctx, r, log, "rm -rf -- "+shellquote.Quote(dir)+" && mkdir -p -- "+shellquote.Quote(parent)); err != nil {
		return res, err
	}

	// 2. Проект на сервер.
	if req.GitURL != "" {
		if err := cloneGit(ctx, r, log, req, dir, say); err != nil {
			return res, err
		}
	} else {
		if err := upload(ctx, r, log, req.Archive, dir, say); err != nil {
			return res, err
		}
	}

	// 3. Тип проекта.
	kind, err := detect(ctx, r, dir)
	if err != nil {
		return res, err
	}
	res.Mode = kind
	cd := "cd " + shellquote.Quote(dir) + " && "
	svc := docker.New(r)

	switch kind {
	case "compose":
		say("▶ Найден docker-compose — запускаю docker compose up -d --build (проект %s)", req.Name)
		if len(req.Ports)+len(req.Env)+len(req.Volumes) > 0 {
			say("ℹ Порты, переменные и тома из формы для compose не используются — настройте их в docker-compose.yml")
		}
		if err := step(ctx, r, log, cd+"docker compose -p "+shellquote.Quote(req.Name)+" up -d --build"); err != nil {
			return res, fmt.Errorf("docker compose завершился с ошибкой (нужен Docker Compose v2: команда «docker compose»): %w", err)
		}
	default: // dockerfile
		image := req.Name + ":latest"
		say("▶ Найден Dockerfile — собираю образ %s", image)
		if err := step(ctx, r, log, cd+"docker build -t "+shellquote.Quote(image)+" ."); err != nil {
			return res, fmt.Errorf("сборка образа не удалась: %w", err)
		}
		if req.Replace {
			say("▶ Удаляю старый контейнер %s (если он есть)", req.Name)
			// Ошибка «нет такого контейнера» — нормальна, поэтому результат не проверяем.
			_, _ = r.Exec(ctx, "docker rm -f -- "+shellquote.Quote(req.Name))
		}
		say("▶ Запускаю контейнер %s", req.Name)
		id, err := svc.RunContainer(ctx, docker.RunOptions{
			Image: image, Name: req.Name, Ports: req.Ports, Env: req.Env, Volumes: req.Volumes, Restart: req.Restart,
		})
		if err != nil {
			return res, fmt.Errorf("контейнер не запустился: %w", err)
		}
		res.ID = shortID(id)
		say("  контейнер запущен, id %s", res.ID)
	}
	say("✔ Готово")
	return res, nil
}

// shortID — укорачивает идентификатор контейнера до 12 символов, как это делает docker ps.
func shortID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// step выполняет команду, показывая вывод; ненулевой код выхода — ошибка.
func step(ctx context.Context, r Runner, log io.Writer, cmd string) error {
	code, err := r.Run(ctx, cmd, nil, log)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("команда завершилась с кодом %d", code)
	}
	return nil
}

// upload отправляет проверенный архив на сервер: tar пишется в stdin команды «tar -x».
func upload(ctx context.Context, r Runner, log io.Writer, plan *Plan, dir string, say func(string, ...any)) error {
	say("▶ Загрузка проекта на сервер (%d файлов, %s)", plan.Files, humanSize(plan.Bytes))
	if plan.Prefix != "" {
		say("  общая папка «%s» снята — корнем проекта стало её содержимое", plan.Prefix)
	}
	if plan.Skipped > 0 {
		say("  пропущено особых файлов (ссылки, устройства): %d", plan.Skipped)
	}
	pr, pw := io.Pipe()
	werr := make(chan error, 1)
	go func() {
		err := plan.WriteTar(pw)
		_ = pw.CloseWithError(err) // nil → обычный EOF
		werr <- err
	}()
	code, err := r.Run(ctx, "mkdir -p -- "+shellquote.Quote(dir)+" && tar -xf - -C "+shellquote.Quote(dir), pr, log)
	_ = pr.Close() // если сервер завершил команду раньше, освобождаем горутину-писателя
	if e := <-werr; e != nil && !errors.Is(e, io.ErrClosedPipe) {
		return e // архив не прошёл проверку во время отправки
	}
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("распаковка на сервере не удалась (код %d); на сервере нужна команда tar", code)
	}
	return nil
}

// cloneGit клонирует репозиторий на сервере (нужен установленный git).
func cloneGit(ctx context.Context, r Runner, log io.Writer, req Request, dir string, say func(string, ...any)) error {
	say("▶ git clone %s", req.GitURL)
	if res, err := r.Exec(ctx, "command -v git"); err != nil {
		return err
	} else if res.ExitCode != 0 {
		return errors.New("на сервере не установлен git (sudo apt install git)")
	}
	args := []string{"clone", "--depth", "1"}
	if req.GitBranch != "" {
		args = append(args, "--branch", req.GitBranch)
	}
	args = append(args, "--", req.GitURL, dir)
	// GIT_TERMINAL_PROMPT=0 — не ждать ввода логина/пароля (иначе команда зависла бы на закрытом репозитории).
	if err := step(ctx, r, log, "GIT_TERMINAL_PROMPT=0 git "+shellquote.Join(args...)); err != nil {
		return fmt.Errorf("git clone не удался (репозиторий должен быть публичным): %w", err)
	}
	return nil
}

// detect определяет тип проекта по файлам в корне папки.
func detect(ctx context.Context, r Runner, dir string) (string, error) {
	script := "cd " + shellquote.Quote(dir) + " && " +
		`for f in docker-compose.yml docker-compose.yaml compose.yml compose.yaml; do [ -f "$f" ] && echo compose && exit 0; done; ` +
		`[ -f Dockerfile ] && echo dockerfile && exit 0; echo none`
	res, err := r.Exec(ctx, script)
	if err != nil {
		return "", err
	}
	switch kind := strings.TrimSpace(res.Stdout); kind {
	case "compose", "dockerfile":
		return kind, nil
	}
	return "", errors.New("в корне проекта нет ни Dockerfile, ни docker-compose.yml")
}

// humanSize — переводит размер в байтах в читаемый вид: Б, КБ или МБ.
func humanSize(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f МБ", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f КБ", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d Б", n)
}

var _ Runner = (*sshpool.Conn)(nil) // Conn должен удовлетворять интерфейсу

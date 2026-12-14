// Пакет validate проверяет пользовательский ввод до того, как он попадёт в
// команду docker. Это вторая линия защиты от внедрения команд: первая —
// экранирование в пакете shellquote. Допускаются только разумные символы.
package validate

import (
	"errors"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
)

// ErrInvalid оборачивает все ошибки проверки; API превращает его в HTTP 400.
var ErrInvalid = errors.New("invalid input")

// invalid — создаёт ошибку «недопустимое значение», которую обработчики превращают в ответ 400 invalid_request.
func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

var (
	reContainer  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
	reImage      = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_./:@-]{0,255}$`)
	reSearch     = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_./-]{0,127}$`)
	reDeployName = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,62}$`)
	reGitURL     = regexp.MustCompile(`^https://[a-zA-Z0-9][a-zA-Z0-9.-]{0,252}(:[0-9]{1,5})?/[a-zA-Z0-9._~%+@/-]{1,300}$`)
	reGitBranch  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._/-]{0,100}$`)
	reVolume     = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
	reEnvKey     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
	rePort       = regexp.MustCompile(`^(\d{1,5}):(\d{1,5})(/(tcp|udp))?$`)
	reMount      = regexp.MustCompile(`^(/[A-Za-z0-9_./-]*|[a-zA-Z0-9][a-zA-Z0-9_.-]*):/[A-Za-z0-9_./-]*(:(ro|rw))?$`)
	reHostName   = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)
	reUsername   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.@-]{0,63}$`)
)

// ContainerRef проверяет имя или (короткий/полный) идентификатор контейнера.
func ContainerRef(s string) error {
	if !reContainer.MatchString(s) {
		return invalid("некорректное имя или id контейнера")
	}
	return nil
}

// ImageRef проверяет ссылку на образ: repo, repo:tag, registry/repo:tag, sha256-id.
func ImageRef(s string) error {
	if !reImage.MatchString(s) || strings.Contains(s, "..") {
		return invalid("некорректное имя образа")
	}
	return nil
}

// SearchTerm проверяет поисковый запрос образа (одно слово без пробелов и спецсимволов).
func SearchTerm(s string) error {
	if !reSearch.MatchString(s) {
		return invalid("некорректный запрос поиска (латиница, цифры, . _ - /)")
	}
	return nil
}

// DeployName проверяет имя развёртывания: оно же имя контейнера, тега образа,
// проекта compose и папки на сервере, поэтому только строчные буквы, цифры и . _ -
func DeployName(s string) error {
	if !reDeployName.MatchString(s) {
		return invalid("имя развёртывания: строчные латинские буквы, цифры, . _ - (до 63 символов)")
	}
	return nil
}

// GitURL проверяет адрес репозитория: только https, без параметров запроса и
// пробелов (схемы ssh://, file://, ext:: и прочие запрещены).
func GitURL(s string) error {
	if !reGitURL.MatchString(s) || strings.Contains(s, "..") {
		return invalid("адрес репозитория должен быть вида https://хост/путь/репозиторий.git")
	}
	return nil
}

// GitBranch проверяет имя ветки или тега.
func GitBranch(s string) error {
	if !reGitBranch.MatchString(s) || strings.Contains(s, "..") {
		return invalid("некорректное имя ветки")
	}
	return nil
}

// VolumeName проверяет имя тома.
func VolumeName(s string) error {
	if !reVolume.MatchString(s) {
		return invalid("некорректное имя тома")
	}
	return nil
}

// EnvVar проверяет переменную окружения вида KEY=VALUE.
func EnvVar(s string) error {
	key, val, ok := strings.Cut(s, "=")
	if !ok || !reEnvKey.MatchString(key) {
		return invalid("переменная окружения должна иметь вид KEY=VALUE")
	}
	if strings.ContainsAny(val, "\x00\r\n") || len(val) > 4096 {
		return invalid("недопустимое значение переменной %s", key)
	}
	return nil
}

// PortMapping проверяет проброс порта контейнера: "8080:80" или "8080:80/tcp".
func PortMapping(s string) error {
	m := rePort.FindStringSubmatch(s)
	if m == nil {
		return invalid("порт должен иметь вид 8080:80 или 8080:80/tcp")
	}
	for _, p := range m[1:3] {
		n, _ := strconv.Atoi(p)
		if n < 1 || n > 65535 {
			return invalid("порт вне диапазона 1-65535")
		}
	}
	return nil
}

// VolumeMount проверяет монтирование: "myvol:/data", "/srv/x:/data:ro".
func VolumeMount(s string) error {
	if !reMount.MatchString(s) || strings.Contains(s, "..") {
		return invalid("том должен иметь вид имя:/путь[:ro]")
	}
	return nil
}

// RestartPolicy проверяет политику перезапуска.
func RestartPolicy(s string) error {
	switch s {
	case "", "no", "always", "unless-stopped", "on-failure":
		return nil
	}
	return invalid("неизвестная политика перезапуска")
}

// HostName проверяет DNS-имя или IP-адрес.
func HostName(s string) error {
	if net.ParseIP(s) != nil {
		return nil
	}
	if !reHostName.MatchString(s) {
		return invalid("некорректный адрес сервера")
	}
	return nil
}

// Username проверяет имя пользователя SSH.
func Username(s string) error {
	if !reUsername.MatchString(s) {
		return invalid("некорректное имя пользователя")
	}
	return nil
}

// Port проверяет номер порта в диапазоне [min, 65535].
func Port(n, min int) error {
	if n < min || n > 65535 {
		return invalid("порт должен быть в диапазоне %d-65535", min)
	}
	return nil
}

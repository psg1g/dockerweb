// Пакет api — HTTP-слой: маршруты, CORS, сеансы и перевод ошибок в JSON.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/psg1g/dockerweb/backend/internal/docker"
	"github.com/psg1g/dockerweb/backend/internal/sshpool"
	"github.com/psg1g/dockerweb/backend/internal/validate"
)

// errorBody — единый формат ошибки для интерфейса: машинный код, понятное сообщение и необязательные подробности.
type errorBody struct {
	Error struct {
		Code    string         `json:"code"`
		Message string         `json:"message"`
		Details map[string]any `json:"details,omitempty"`
	} `json:"error"`
}

// writeJSON — записывает ответ в формате JSON с нужным HTTP-статусом.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeError — отправляет ошибку в едином формате {error: {code, message, details}}: по коду интерфейс показывает понятное сообщение.
func writeError(w http.ResponseWriter, status int, code, msg string, details map[string]any) {
	var b errorBody
	b.Error.Code, b.Error.Message, b.Error.Details = code, msg, details
	writeJSON(w, status, b)
}

// fail превращает любую ошибку приложения в понятный JSON-ответ с нужным HTTP-статусом.
func (s *Server) fail(w http.ResponseWriter, err error) {
	// 1) Проблема с ключом сервера: новый — просим подтвердить отпечаток, изменился — блокируем (возможна подмена).
	var hk *sshpool.HostKeyError
	if errors.As(err, &hk) {
		code, msg := "host_key_unknown", "Ключ сервера ещё не подтверждён. Сверьте отпечаток и подтвердите подключение."
		if hk.Kind == "changed" {
			code, msg = "host_key_changed", "Ключ сервера изменился! Возможна подмена сервера — подключение заблокировано."
		}
		writeError(w, http.StatusConflict, code, msg, map[string]any{
			"host": hk.HostPort, "keyType": hk.KeyType, "fingerprint": hk.Fingerprint, "expected": hk.Expected,
		})
		return
	}
	// 2) Docker на сервере вернул ошибку: по её виду подбираем код ответа (нет docker, нет прав, не найдено, конфликт).
	var ce *docker.CommandError
	if errors.As(err, &ce) {
		switch ce.Kind {
		case docker.KindNotInstalled:
			writeError(w, http.StatusFailedDependency, "docker_not_installed", "На сервере не найден docker. Установите Docker или проверьте PATH.", nil)
		case docker.KindPermission:
			writeError(w, http.StatusForbidden, "docker_permission", "Нет прав на доступ к Docker. Добавьте пользователя в группу docker.", map[string]any{"stderr": ce.Stderr})
		case docker.KindNotFound:
			writeError(w, http.StatusNotFound, "docker_not_found", ce.Stderr, nil)
		case docker.KindConflict:
			writeError(w, http.StatusConflict, "docker_conflict", ce.Stderr, nil)
		default:
			writeError(w, http.StatusUnprocessableEntity, "docker_error", ce.Stderr, nil)
		}
		return
	}
	// 3) Остальные ошибки: неверный ввод, вход, лимиты, обрыв связи, таймаут. Что не узнали — внутренняя ошибка (подробности только в логе).
	switch {
	// Неверный ввод: показываем текст проверки без служебного префикса.
	case errors.Is(err, validate.ErrInvalid):
		writeError(w, http.StatusBadRequest, "invalid_request", strings.TrimPrefix(err.Error(), validate.ErrInvalid.Error()+": "), nil)
	// Логин, пароль или ключ не подошли (сервер доступен).
	case errors.Is(err, sshpool.ErrAuth):
		writeError(w, http.StatusUnauthorized, "auth_failed", "Не удалось войти: неверный логин, пароль или ключ.", nil)
	case errors.Is(err, sshpool.ErrPassphraseRequired):
		writeError(w, http.StatusBadRequest, "passphrase_required", "Приватный ключ зашифрован: укажите парольную фразу.", nil)
	case errors.Is(err, sshpool.ErrPoolFull):
		writeError(w, http.StatusServiceUnavailable, "pool_full", "Достигнут лимит одновременных подключений. Попробуйте позже.", nil)
	case errors.Is(err, sshpool.ErrPortInUse):
		writeError(w, http.StatusConflict, "port_in_use", "Этот локальный порт уже занят.", nil)
	// До сервера не достучались: неверный адрес или порт, сервер выключен, сеть недоступна.
	case errors.Is(err, sshpool.ErrConnect):
		writeError(w, http.StatusBadGateway, "connect_failed", "Не удалось подключиться к серверу: проверьте адрес, порт и доступность.", nil)
	// Соединение было, но оборвалось и не восстановилось.
	case errors.Is(err, sshpool.ErrNotConnected), errors.Is(err, sshpool.ErrConnection):
		writeError(w, http.StatusBadGateway, "connection_lost", "SSH-соединение потеряно и не восстановилось.", nil)
	case errors.Is(err, context.DeadlineExceeded):
		writeError(w, http.StatusGatewayTimeout, "timeout", "Команда выполнялась слишком долго и была прервана.", nil)
	// Клиент закрыл вкладку или отменил запрос; 499 — нестандартный код, принятый для такого случая.
	case errors.Is(err, context.Canceled):
		writeError(w, 499, "canceled", "Запрос отменён.", nil)
	default:
		slog.Error("internal error", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "Внутренняя ошибка сервера.", nil)
	}
}

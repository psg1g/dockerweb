// Пакет config читает настройки сервера из переменных окружения.
package config

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config — все настройки приложения.
type Config struct {
	ListenAddr        string        // LISTEN_ADDR, по умолчанию только localhost
	AllowedOrigins    []string      // CORS_ORIGINS, список через запятую
	CookieSecure      bool          // COOKIE_SECURE (true при HTTPS)
	CookieSameSite    http.SameSite // COOKIE_SAMESITE: lax | strict | none
	IdleTimeout       time.Duration // IDLE_TIMEOUT: закрывать неактивные SSH-соединения
	KeepAliveInterval time.Duration // KEEPALIVE_INTERVAL: период проверки соединения
	CommandTimeout    time.Duration // COMMAND_TIMEOUT: лимит выполнения одной команды
	DialTimeout       time.Duration // DIAL_TIMEOUT: лимит установки SSH-соединения
	MaxConnections    int           // MAX_CONNECTIONS: размер пула
	LoginRatePerMin   int           // LOGIN_RATE_PER_MIN: попыток входа в минуту с одного IP
	KnownHostsFile    string        // KNOWN_HOSTS_FILE: доверенные отпечатки серверов
	InsecureHostKey   bool          // INSECURE_HOST_KEY: НЕ проверять ключ сервера (только dev!)
	MongoURI          string        // MONGO_URI: строка подключения к MongoDB; пусто — журнал только в памяти
	MongoDB           string        // MONGO_DB: имя базы данных
	JournalTTLDays    int           // JOURNAL_TTL_DAYS: через сколько дней MongoDB удаляет записи (0 — никогда)
	DeployMaxMB       int           // DEPLOY_MAX_MB: максимальный размер загружаемого проекта для развёртывания
	DeployTimeout     time.Duration // DEPLOY_TIMEOUT: лимит на всё развёртывание (сборка образа может быть долгой)
}

// Load читает настройки из окружения процесса.
func Load() (Config, error) { return FromGetenv(os.Getenv) }

// FromGetenv — то же, но с подменяемым источником (удобно для тестов).
func FromGetenv(get func(string) string) (Config, error) {
	str := func(key, def string) string {
		if v := strings.TrimSpace(get(key)); v != "" {
			return v
		}
		return def
	}
	var err error
	dur := func(key, def string) time.Duration {
		d, e := time.ParseDuration(str(key, def))
		if e != nil && err == nil {
			err = fmt.Errorf("%s: %w", key, e)
		}
		return d
	}
	num := func(key string, def int) int {
		n, e := strconv.Atoi(str(key, strconv.Itoa(def)))
		if e != nil && err == nil {
			err = fmt.Errorf("%s: %w", key, e)
		}
		return n
	}
	flag := func(key string) bool {
		b, _ := strconv.ParseBool(str(key, "false"))
		return b
	}

	c := Config{
		ListenAddr:        str("LISTEN_ADDR", "127.0.0.1:8080"),
		CookieSecure:      flag("COOKIE_SECURE"),
		IdleTimeout:       dur("IDLE_TIMEOUT", "30m"),
		KeepAliveInterval: dur("KEEPALIVE_INTERVAL", "30s"),
		CommandTimeout:    dur("COMMAND_TIMEOUT", "30s"),
		DialTimeout:       dur("DIAL_TIMEOUT", "10s"),
		MaxConnections:    num("MAX_CONNECTIONS", 20),
		LoginRatePerMin:   num("LOGIN_RATE_PER_MIN", 10),
		KnownHostsFile:    str("KNOWN_HOSTS_FILE", "./data/known_hosts.json"),
		InsecureHostKey:   flag("INSECURE_HOST_KEY"),
		MongoURI:          str("MONGO_URI", ""),
		MongoDB:           str("MONGO_DB", "dockerweb"),
		JournalTTLDays:    num("JOURNAL_TTL_DAYS", 90),
		DeployMaxMB:       num("DEPLOY_MAX_MB", 50),
		DeployTimeout:     dur("DEPLOY_TIMEOUT", "15m"),
	}
	if err != nil {
		return Config{}, err
	}

	switch strings.ToLower(str("COOKIE_SAMESITE", "lax")) {
	case "lax":
		c.CookieSameSite = http.SameSiteLaxMode
	case "strict":
		c.CookieSameSite = http.SameSiteStrictMode
	case "none":
		c.CookieSameSite = http.SameSiteNoneMode
	default:
		return Config{}, fmt.Errorf("COOKIE_SAMESITE: допустимы lax, strict, none")
	}
	if c.CookieSameSite == http.SameSiteNoneMode && !c.CookieSecure {
		return Config{}, fmt.Errorf("COOKIE_SAMESITE=none требует COOKIE_SECURE=true (иначе браузер отклонит cookie)")
	}

	origins, oerr := parseOrigins(str("CORS_ORIGINS", "http://localhost:5173,http://127.0.0.1:5173"))
	if oerr != nil {
		return Config{}, oerr
	}
	c.AllowedOrigins = origins

	if c.JournalTTLDays < 0 || c.DeployMaxMB < 1 {
		return Config{}, fmt.Errorf("JOURNAL_TTL_DAYS не может быть отрицательным, DEPLOY_MAX_MB — меньше 1")
	}
	if c.MaxConnections < 1 || c.LoginRatePerMin < 1 {
		return Config{}, fmt.Errorf("MAX_CONNECTIONS и LOGIN_RATE_PER_MIN должны быть положительными")
	}
	return c, nil
}

// parseOrigins проверяет список источников CORS. Звёздочка запрещена: вместе с
// cookie (credentials) браузеры её всё равно не принимают, а без cookie она
// открыла бы API любому сайту.
func parseOrigins(raw string) ([]string, error) {
	var out []string
	for _, o := range strings.Split(raw, ",") {
		o = strings.TrimRight(strings.TrimSpace(o), "/")
		if o == "" {
			continue
		}
		if o == "*" {
			return nil, fmt.Errorf("CORS_ORIGINS: символ * не допускается, перечислите источники явно")
		}
		u, err := url.Parse(o)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Path != "" {
			return nil, fmt.Errorf("CORS_ORIGINS: %q не похож на origin (пример: http://localhost:5173)", o)
		}
		out = append(out, o)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("CORS_ORIGINS: нужен хотя бы один источник")
	}
	return out, nil
}

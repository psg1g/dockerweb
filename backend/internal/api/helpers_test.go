package api

import (
	"net/http"
	"net/http/cookiejar"
	"testing"

	"github.com/psg1g/dockerweb/backend/internal/sshpool"
)

func newJar() (http.CookieJar, error) { return cookiejar.New(nil) }

// poolFirst возвращает единственное соединение пула (для проверок в тестах).
func poolFirst(p *sshpool.Pool) (*sshpool.Conn, bool) { return p.First() }

// fakeOf достаёт заглушку клиента из соединения, чтобы посмотреть выполненные команды.
func fakeOf(t *testing.T, c *sshpool.Conn) *fakeClient {
	t.Helper()
	f, ok := c.ClientForTest().(*fakeClient)
	if !ok {
		t.Fatal("клиент не fakeClient")
	}
	return f
}

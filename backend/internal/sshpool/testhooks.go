package sshpool

// Методы ниже нужны только тестам соседних пакетов.

// First возвращает любое (единственное в тесте) соединение пула.
func (p *Pool) First() (*Conn, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	for _, c := range p.conns {
		return c, true
	}
	return nil, false
}

// ClientForTest возвращает текущий клиент соединения.
func (c *Conn) ClientForTest() Client {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.client
}

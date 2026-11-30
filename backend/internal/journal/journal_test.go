package journal

import "testing"

func TestRingBuffer(t *testing.T) {
	j := New(3)
	for _, a := range []string{"a", "b", "c", "d"} {
		j.Add(Entry{Action: a})
	}
	got := j.List()
	if len(got) != 3 || got[0].Action != "d" || got[2].Action != "b" {
		t.Fatalf("неожиданный порядок: %+v", got)
	}
}

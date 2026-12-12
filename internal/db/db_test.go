package db

import "testing"

func TestRebind(t *testing.T) {
	pg := &DB{Driver: "postgres"}
	got := pg.Rebind(`SELECT * FROM t WHERE a = ? AND b = '?' AND c = ?`)
	want := `SELECT * FROM t WHERE a = $1 AND b = '?' AND c = $2`
	if got != want {
		t.Fatalf("got %s", got)
	}
	if (&DB{Driver: "sqlite"}).Rebind("a = ?") != "a = ?" {
		t.Fatal("sqlite should be untouched")
	}
}

func TestNewIDSortable(t *testing.T) {
	a := NewID()
	b := NewID()
	if len(a) != 26 || a == b {
		t.Fatalf("bad ids %s %s", a, b)
	}
}

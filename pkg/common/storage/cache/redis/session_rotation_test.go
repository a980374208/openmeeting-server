package redis

import "testing"

func TestGraceKeyRotation(t *testing.T) {
	old := NewSession(nil, "old").(*Session)
	encoded, err := old.sealGrace([]byte("pair"))
	if err != nil {
		t.Fatal(err)
	}
	rotated := NewSession(nil, "new", "old").(*Session)
	plain, err := rotated.openGrace(encoded)
	if err != nil || string(plain) != "pair" {
		t.Fatal("previous key failed")
	}
	encoded, err = rotated.sealGrace(plain)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = old.openGrace(encoded); err == nil {
		t.Fatal("rotated writer used old key")
	}
}

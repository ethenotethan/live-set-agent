package secret

import (
	"bytes"
	"testing"
)

func TestSealAndOpen(t *testing.T) {
	box, err := New(bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	sealed, _ := box.SealString("sets.goal", "make us dance")
	if bytes.Contains(sealed, []byte("dance")) {
		t.Fatal("the sealed value contains the plaintext")
	}
	if again, _ := box.SealString("sets.goal", "make us dance"); bytes.Equal(sealed, again) {
		t.Fatal("sealing the same text twice gave the same bytes")
	}
	if got, err := box.OpenString("sets.goal", sealed); err != nil || got != "make us dance" {
		t.Fatalf("open: %q %v", got, err)
	}
	if _, err := box.OpenString("users.email", sealed); err == nil {
		t.Fatal("a value sealed for one column opened as another")
	}
	other, _ := New(bytes.Repeat([]byte{2}, 32))
	if _, err := other.OpenString("sets.goal", sealed); err == nil {
		t.Fatal("a different key opened the value")
	}
	sealed[len(sealed)-1] ^= 1
	if _, err := box.OpenString("sets.goal", sealed); err == nil {
		t.Fatal("a tampered value opened")
	}
	if empty, _ := box.SealString("sets.goal", ""); empty != nil {
		t.Fatal("empty text should stay empty")
	}
}

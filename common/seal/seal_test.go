package seal

import (
	"bytes"
	"encoding/base64"
	"testing"
)

func TestSealIsBoundToPlace(t *testing.T) {
	key, err := New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	sealed := key.Seal([]byte("hunter2"), "secret/a/PASSWORD")
	if bytes.Contains(sealed, []byte("hunter2")) {
		t.Fatal("value is stored in the clear")
	}
	got, err := key.Open(sealed, "secret/a/PASSWORD")
	if err != nil || string(got) != "hunter2" {
		t.Fatalf("Open = %q, %v", got, err)
	}
	if _, err := key.Open(sealed, "secret/b/PASSWORD"); err == nil {
		t.Fatal("value moved to another place must not open")
	}
}

func TestNewRejectsShortKey(t *testing.T) {
	if _, err := New("c2hvcnQ="); err == nil {
		t.Fatal("want error")
	}
}

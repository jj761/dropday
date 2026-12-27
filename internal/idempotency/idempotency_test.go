package idempotency

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func hash(t *testing.T, endpoint, body string) []byte {
	t.Helper()
	r, err := NewRequest("u", "k", endpoint, []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	return r.Hash
}

func TestHashIgnoresFormattingButNotMeaning(t *testing.T) {
	base := hash(t, "POST /a", `{"a":1,"b":[1,2]}`)
	if !bytes.Equal(base, hash(t, "POST /a", ` { "b" : [1, 2], "a" : 1 } `)) {
		t.Error("spacing or field order changed the hash")
	}
	for name, other := range map[string][]byte{
		"endpoint":    hash(t, "POST /b", `{"a":1,"b":[1,2]}`),
		"value":       hash(t, "POST /a", `{"a":2,"b":[1,2]}`),
		"array order": hash(t, "POST /a", `{"a":1,"b":[2,1]}`),
		"no body":     hash(t, "POST /a", ``),
	} {
		if bytes.Equal(base, other) {
			t.Errorf("a different %s gave the same hash", name)
		}
	}
	// These two differ only beyond what a float64 can hold.
	if bytes.Equal(hash(t, "x", `9007199254740993`), hash(t, "x", `9007199254740992`)) {
		t.Error("large numbers were rounded")
	}
}

func TestBadBodyIsRejected(t *testing.T) {
	for _, body := range []string{`{`, `{} {}`, `nope`} {
		if _, err := NewRequest("u", "k", "x", []byte(body)); err == nil {
			t.Errorf("%q was accepted", body)
		}
	}
}

func TestValidKey(t *testing.T) {
	for key, want := range map[string]bool{
		"abc-DEF_123": true, "": false, "a b": false, "a.b": false,
		strings.Repeat("a", 64): true, strings.Repeat("a", 65): false,
	} {
		if ValidKey(key) != want {
			t.Errorf("ValidKey(%q) = %v", key, !want)
		}
	}
}

func TestRunRetriesOnlyDuplicates(t *testing.T) {
	calls := 0
	err := Run(func() error {
		if calls++; calls == 1 {
			return ErrDuplicate
		}
		return nil
	})
	if err != nil || calls != 2 {
		t.Errorf("calls = %d, err = %v", calls, err)
	}
	calls = 0
	if err := Run(func() error { calls++; return ErrDuplicate }); !errors.Is(err, ErrDuplicate) || calls != maxLoops {
		t.Errorf("calls = %d, err = %v", calls, err)
	}
	calls = 0
	if err := Run(func() error { calls++; return ErrKeyReused }); !errors.Is(err, ErrKeyReused) || calls != 1 {
		t.Errorf("calls = %d, err = %v", calls, err)
	}
}

package ulid

import (
	"errors"
	"testing"
	"time"
)

// The 16 bytes of a ULID and its 26 characters are 1 id in 2 forms. The
// example of the ULID specification, 01ARZ3NDEKTSV4RRFFQ69G5FAV, is the
// number 01563E3A B5D3D676 4C61EFB9 9302BD5B: each character is 5 bits in
// the alphabet 0-9 A-Z with no I, L, O and U, and the first is 3.
func TestBytesAndCharactersAreOneID(t *testing.T) {
	for s, want := range map[string][16]byte{
		"00000000000000000000000000": {},
		"7ZZZZZZZZZZZZZZZZZZZZZZZZZ": {255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
		"01ARZ3NDEKTSV4RRFFQ69G5FAV": {0x01, 0x56, 0x3E, 0x3A, 0xB5, 0xD3, 0xD6, 0x76, 0x4C, 0x61, 0xEF, 0xB9, 0x93, 0x02, 0xBD, 0x5B},
	} {
		got, err := Parse(s)
		if err != nil || got != want {
			t.Errorf("Parse(%q) = %X, %v; want %X", s, got, err, want)
		}
		if back := Encode(want); back != s {
			t.Errorf("Encode(%X) = %q, want %q", want, back, s)
		}
	}
	for i := 0; i < 1000; i++ {
		s := New()
		b, err := Parse(s)
		if err != nil || Encode(b) != s {
			t.Fatalf("Parse(%q) = %X, %v, and Encode of it is %q", s, b, err, Encode(b))
		}
	}
}

// A text that is not a ULID has no bytes: 25 characters and 27, a letter
// that the alphabet does not have, a small letter, and a first character
// of more than 7, which is a number of more than 128 bits.
func TestParseRefusesWhatIsNoULID(t *testing.T) {
	for _, s := range []string{
		"",
		"01ARZ3NDEKTSV4RRFFQ69G5FA",
		"01ARZ3NDEKTSV4RRFFQ69G5FAVV",
		"01ARZ3NDEKTSV4RRFFQ69G5FAU",
		"01arz3ndektsv4rrffq69g5fav",
		"81ARZ3NDEKTSV4RRFFQ69G5FAV",
	} {
		if b, err := Parse(s); !errors.Is(err, ErrInvalid) || b != ([16]byte{}) {
			t.Errorf("Parse(%q) = %X, %v; want no bytes and ErrInvalid", s, b, err)
		}
	}
}

// NewBytes is New in the other form: its time is now, and 2 ids are in
// the order in which they were made.
func TestNewBytesIsANewULID(t *testing.T) {
	before := time.Now()
	a, b := NewBytes(), NewBytes()
	at, err := Time(Encode(a))
	if err != nil || at.Before(before.Add(-time.Second)) || at.After(time.Now().Add(time.Second)) {
		t.Errorf("the id has the time %s (%v), want now, %s", at, err, before.UTC())
	}
	if Encode(a) >= Encode(b) {
		t.Errorf("the ids %q and %q are not in the order in which they were made", Encode(a), Encode(b))
	}
}

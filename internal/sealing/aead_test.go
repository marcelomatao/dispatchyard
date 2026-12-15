package sealing

import (
	"bytes"
	"errors"
	"testing"
)

func TestSealOpen(t *testing.T) {
	key := bytes.Repeat([]byte{7}, KeySize)
	other := bytes.Repeat([]byte{8}, KeySize)
	ad := additionalData([]byte("purpose"), []byte("c-alice"))
	sealed, err := seal(key, 1, []byte("plain"), ad)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := open(key, 1, sealed, ad); err != nil || string(got) != "plain" {
		t.Fatalf("open = %q, %v", got, err)
	}
	cases := []struct {
		name    string
		key     []byte
		version byte
		sealed  []byte
		ad      []byte
	}{
		{"other key", other, 1, sealed, ad},
		{"other version", key, 2, sealed, ad},
		{"other additional data", key, 1, sealed, additionalData([]byte("purpose"), []byte("c-bob"))},
		{"version byte changed", key, 2, append([]byte{2}, sealed[1:]...), ad},
		{"too short", key, 1, sealed[:1+nonceSize+tagSize-1], ad},
		{"empty", key, 1, nil, ad},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := open(tc.key, tc.version, tc.sealed, tc.ad); !errors.Is(err, errOpen) {
				t.Fatalf("err = %v, want errOpen", err)
			}
		})
	}
}

func TestAdditionalDataIsUnambiguous(t *testing.T) {
	a := additionalData([]byte("ab"), []byte("c"))
	b := additionalData([]byte("a"), []byte("bc"))
	c := additionalData([]byte("abc"))
	if bytes.Equal(a, b) || bytes.Equal(a, c) || bytes.Equal(b, c) {
		t.Fatal("different parts gave the same additional data")
	}
}

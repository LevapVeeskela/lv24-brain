package auth

import (
	"strings"
	"testing"
)

func TestNewUserCodeFormatAndAlphabet(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		// Act
		code, err := NewUserCode()
		// Assert
		if err != nil {
			t.Fatalf("NewUserCode: %v", err)
		}
		if len(code) != UserCodeLength+1 || code[4] != '-' {
			t.Fatalf("code %q is not XXXX-XXXX", code)
		}
		normalized := NormalizeUserCode(code)
		if normalized == "" || strings.Contains(normalized, "-") {
			t.Fatalf("code %q does not normalize", code)
		}
		seen[normalized] = true
	}
	if len(seen) < 195 {
		t.Fatalf("only %d distinct codes in 200 draws", len(seen))
	}
}

func TestNormalizeUserCode(t *testing.T) {
	cases := map[string]string{
		"bcdf-ghjk":   "BCDFGHJK",
		" BCDF GHJK ": "BCDFGHJK",
		"BCDFGHJK":    "BCDFGHJK",
		"BCDF-GHJ":    "",
		"ABCD-GHJK":   "", // vowel
		"BCDF-GHJ1":   "", // digit
		"BCDF-GHJKL":  "",
		"":            "",
	}
	for raw, want := range cases {
		if got := NormalizeUserCode(raw); got != want {
			t.Errorf("NormalizeUserCode(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestNewDeviceCodeEntropy(t *testing.T) {
	first, err := NewDeviceCode()
	if err != nil {
		t.Fatal(err)
	}
	second, err := NewDeviceCode()
	if err != nil {
		t.Fatal(err)
	}
	// 32 bytes as unpadded base64url are 43 characters.
	if len(first) != 43 || first == second {
		t.Fatalf("device codes %q / %q", first, second)
	}
}

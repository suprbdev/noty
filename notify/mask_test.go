package notify

import "testing"

func TestSecretMasker(t *testing.T) {
	mask := secretMasker(map[string]string{"SHORT": "abc", "TOKEN": "s3cr3t", "LONG": "s3cr3t-and-more", "ESC": "ab+cd/ef=="})
	got := mask("abc s3cr3t s3cr3t-and-more ab%2Bcd%2Fef%3D%3D ab+cd%2Fef==")
	if want := "abc ${TOKEN} ${LONG} ${ESC} ${ESC}"; got != want {
		t.Errorf("mask = %q, want %q", got, want)
	}
	if got := secretMasker(nil)("unchanged"); got != "unchanged" {
		t.Errorf("empty masker changed input: %q", got)
	}
}

package authz

import (
	"errors"
	"fmt"
	"testing"
)

func TestInstallationBearerRequiresAnInstallationAndProof(t *testing.T) {
	installation, err := NewInstallationSubject("tenant-a", "app-a", "installation-a")
	if err != nil {
		t.Fatal(err)
	}
	member, err := NewMemberSubject("tenant-a", "member-a")
	if err != nil {
		t.Fatal(err)
	}
	digest := [32]byte{1, 58}
	for _, attempt := range []struct {
		subject Subject
		digest  [32]byte
	}{{member, digest}, {Subject{}, digest}, {installation, [32]byte{}}} {
		if _, err := NewInstallationBearer(attempt.subject, attempt.digest); !errors.Is(err, ErrInvalidSubject) {
			t.Fatalf("expected invalid bearer, got %v", err)
		}
	}
	bearer, err := NewInstallationBearer(installation, digest)
	if err != nil || bearer.Subject() != installation || bearer.TokenDigest() != digest {
		t.Fatalf("failed to bind installation credential: %v", err)
	}
	for _, format := range []string{"%v", "%+v", "%#v"} {
		if formatted := fmt.Sprintf(format, bearer); formatted != "[installation bearer]" {
			t.Fatal("formatted bearer did not redact its proof")
		}
	}
}

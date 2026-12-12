package authz

// InstallationBearer carries an installation subject and the proof used to
// recheck its token against live authorization state. The subject alone carries
// identity coordinates and does not authenticate an installation.
type InstallationBearer struct {
	subject     Subject
	tokenDigest [32]byte
}

// NewInstallationBearer binds a credential digest to an installation subject.
// Callers still verify the token, its lifetime and its current grants.
func NewInstallationBearer(subject Subject, tokenDigest [32]byte) (InstallationBearer, error) {
	if subject.Kind() != Installation || tokenDigest == [32]byte{} {
		return InstallationBearer{}, ErrInvalidSubject
	}
	return InstallationBearer{subject: subject, tokenDigest: tokenDigest}, nil
}

func (bearer InstallationBearer) Subject() Subject      { return bearer.subject }
func (bearer InstallationBearer) TokenDigest() [32]byte { return bearer.tokenDigest }

// String and GoString keep the credential proof out of formatted output.
func (bearer InstallationBearer) String() string   { return "[installation bearer]" }
func (bearer InstallationBearer) GoString() string { return "[installation bearer]" }

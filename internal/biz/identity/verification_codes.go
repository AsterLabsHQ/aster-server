package identity

import "time"

const (
	VerificationPurposeSignIn        = "sign_in"
	VerificationPurposeResetPassword = "reset_password"
	VerificationPurposeAddContact    = "add_contact"
	VerificationPurposeRegister      = "register"
	VerificationPurposeEmergency     = "emergency"
)

type RequestVerificationCodeInput struct {
	Purpose       string `json:"purpose"`
	Kind          string `json:"kind"`
	Target        string `json:"target"`
	SingleAddress bool   `json:"-"`
}

type VerificationChallenge struct {
	ChallengeID  string    `json:"challengeId"`
	ExpiresAt    time.Time `json:"expiresAt"`
	ResendAfter  time.Time `json:"resendAfter"`
	BrowserToken string    `json:"-"`
}

type VerifyCodeInput struct {
	ChallengeID string `json:"challengeId"`
	Code        string `json:"code"`
}

type RegisterAccountInput struct {
	ChallengeID string `json:"challengeId"`
	Code        string `json:"code"`
	Name        string `json:"name"`
	Password    string `json:"password,omitempty"`
}

type ResetAccountPasswordInput struct {
	ChallengeID string `json:"challengeId"`
	Code        string `json:"code"`
	NewPassword string `json:"newPassword"`
}

type AccountContact struct {
	Kind       string    `json:"kind"`
	Value      string    `json:"value"`
	VerifiedAt time.Time `json:"verifiedAt"`
}

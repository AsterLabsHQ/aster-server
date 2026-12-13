package workitem

import "github.com/AsterLabsHQ/aster-server/internal/biz/validate"

func ValidFieldJSON(raw []byte) bool { return validate.ValidFieldJSON(raw) }

package identity

import identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"

var _ identitybiz.Repo = (*Service)(nil)

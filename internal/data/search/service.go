// Package search owns the write side of the search bounded context:
// search_documents indexing/reindexing and search_recent_items recording.
package search

import (
	"context"
	"database/sql"
	"errors"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	searchtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/search"
)

// Service executes search write commands (recent-item marks and search reindexing).
type Service struct {
	tx *platformdb.TxManager
}

// NewService constructs a search write service backed by tx.
func NewService(tx *platformdb.TxManager) *Service {
	return &Service{tx: tx}
}

// Writer returns the transaction-bound search_documents writer owned by this domain.
func (s *Service) Writer() searchtx.Writer {
	return Writer()
}

// Writer returns the stateless transaction-bound search_documents writer.
func Writer() searchtx.Writer {
	return documentWriter{}
}

func applicationOperationForbidden() error {
	return errs.Forbidden(errs.CodeApplicationOperationDenied, "应用身份不能执行此操作")
}

func tenantMembershipRequired() error {
	return errs.Forbidden(errs.CodeTenantMembershipRequired, "需要组织成员权限")
}

func recentSearchItemMissing() error {
	return errs.Concealed("recent_item_not_found", "最近访问对象不存在或无法访问")
}

func searchTenantContext(tx *sql.Tx, subject authz.Subject, permissionID string) (authz.Context[sql.Tx], error) {
	if subject.Kind() == 0 {
		return authz.Context[sql.Tx]{}, tenantMembershipRequired()
	}
	scope, err := authz.NewTenantContext(tx, subject, subject.TenantID(), permissionID)
	if errors.Is(err, authz.ErrSubjectNotAllowed) {
		return authz.Context[sql.Tx]{}, applicationOperationForbidden()
	}
	if errors.Is(err, authz.ErrInvalidContext) {
		return authz.Context[sql.Tx]{}, tenantMembershipRequired()
	}
	return scope, err
}

func requireTenantMember(ctx context.Context, tx *sql.Tx, tenantID, memberID string) error {
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT `+sqlTenantMemberActive, tenantID, memberID).Scan(&active)
	if err != nil {
		return err
	}
	if !active {
		return tenantMembershipRequired()
	}
	return nil
}

package importexport

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/contracts/importexportcontract"
	"ones.local/backend/internal/platform/clock"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
	platformid "ones.local/backend/internal/platform/id"
	"ones.local/backend/internal/platform/validate"
)

type (
	Actor                            = importexportcontract.Actor
	Collaborators                    = importexportcontract.Collaborators
	CellRules                        = importexportcontract.CellRules
	Field                            = importexportcontract.Field
	Option                           = importexportcontract.Option
	Relation                         = importexportcontract.Relation
	ProjectWorkItemType              = importexportcontract.WorkItemType
	ProjectCrossSpaceFieldDefinition = importexportcontract.CrossSpaceField
	ProjectDefinition                = importexportcontract.Definition
	Record                           = importexportcontract.Record
	Schedule                         = importexportcontract.Schedule
	CreateRecordInput                = importexportcontract.CreateRecordInput
	CreateRecordInitialLink          = importexportcontract.CreateRecordInitialLink
	CrossSpaceFieldValue             = importexportcontract.CrossSpaceFieldValue

	recordAccess         = importexportcontract.ProjectAccess
	CrossSpaceRelation   = importexportcontract.CrossSpaceRelation
	crossSpaceLinkRecord = importexportcontract.CrossSpaceEndpoint
	Error                = errs.Error
	scanner              = platformdb.RowScanner
)

type Service struct {
	tx            *platformdb.TxManager
	collaborators Collaborators
	clock         clock.Clock
	ids           platformid.Generator
}

func NewService(tx *platformdb.TxManager, collaborators Collaborators) *Service {
	return &Service{
		tx: tx, collaborators: collaborators, clock: clock.System(), ids: platformid.Default(),
	}
}

var configIdentifier = validate.ConfigIdentifierPattern

const (
	maxRecordHierarchyDepth = 10
	formulaFieldKind        = "formula"
	attachmentFieldKind     = "attachment"
	crossSpaceFieldCreate   = "create"
)

func invalid(code, message string) *Error   { return errs.Invalid(code, message) }
func missing(code, message string) *Error   { return errs.NotFound(code, message) }
func conflict(code, message string) *Error  { return errs.Conflict(code, message) }
func forbidden(code, message string) *Error { return errs.Forbidden(code, message) }

func ValidWorkItemID(id string) bool { return platformid.IsValidUUIDv7(id) }

func invisibleRecord() *Error {
	return missing("record_not_found", "工作项不存在或无法访问")
}

func recordHierarchyWriteForbidden() error {
	return forbidden("record_hierarchy_write_forbidden", "当前授权无法确认层级写入所需的完整结构")
}

func recordLinkCapacityForbidden() error {
	return forbidden("record_link_capacity_forbidden", "现有端点的有上限关联需要项目管理员权限")
}

type recordLinkCapacity struct {
	sourceKnown bool
	targetKnown bool
}

func (capacity recordLinkCapacity) covers(definition Relation) bool {
	return !definition.Hierarchy &&
		(definition.SourceMax == nil || capacity.sourceKnown) && (definition.TargetMax == nil || capacity.targetKnown)
}

func configuredProjectType(definition ProjectDefinition, typeID string) (ProjectWorkItemType, error) {
	for _, kind := range definition.Types {
		if kind.ID == typeID {
			return kind, nil
		}
	}
	return ProjectWorkItemType{}, invalid("unknown_type", "请选择项目采用的工作项类型")
}

func indexBy[T any](items []T, key func(T) string) map[string]T {
	indexed := make(map[string]T, len(items))
	for _, item := range items {
		indexed[key(item)] = item
	}
	return indexed
}

func inTransaction[T any](ctx context.Context, txManager *platformdb.TxManager, opts *sql.TxOptions, run func(*sql.Tx) (T, error)) (T, error) {
	var result T
	err := txManager.WithTx(ctx, opts, func(tx *sql.Tx) error {
		var err error
		result, err = run(tx)
		return err
	})
	if err != nil {
		var zero T
		return zero, err
	}
	return result, nil
}

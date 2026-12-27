// Package workitemqueryfixture connects integration tests and benchmarks to the
// production work-item query/export service without giving legacy packages a
// production dependency.
package workitemqueryfixture

import (
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitemproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/workitem"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	queryworkitem "github.com/AsterLabsHQ/aster-server/internal/data/query/workitem"
)

const (
	MaxCrossRecordProjects              = workitemquery.MaxCrossRecordProjects
	MaxCrossProjectRecordSources        = workitemquery.MaxCrossProjectRecordSources
	MaxCrossProjectRecordFieldMappings  = workitemquery.MaxCrossProjectRecordFieldMappings
	MaxCrossProjectRecordOptionMappings = workitemquery.MaxCrossProjectRecordOptionMappings
	MaxCrossProjectRecordTypeMappings   = workitemquery.MaxCrossProjectRecordTypeMappings

	FormatCSV       = workitemquery.FormatCSV
	FormatXLSX      = workitemquery.FormatXLSX
	ContentTypeCSV  = workitemquery.ContentTypeCSV
	ContentTypeXLSX = workitemquery.ContentTypeXLSX
)

type (
	Service                          = queryworkitem.Service
	Caller                           = workitemquery.Caller
	BusinessLineFilter               = workitemquery.BusinessLineFilter
	RecordQueryFilter                = workitemquery.RecordQueryFilter
	RecordFormulaSort                = workitemquery.RecordFormulaSort
	ProjectViewReadRevision          = workitemquery.ProjectViewReadRevision
	WorkItemRevision                 = workitemquery.WorkItemRevision
	RecordQueryInput                 = workitemquery.RecordQueryInput
	RecordHierarchyParent            = workitemquery.RecordHierarchyParent
	RecordQueryItem                  = workitemquery.RecordQueryItem
	RecordQueryPage                  = workitemquery.RecordQueryPage
	PortableFilter                   = workitemquery.PortableFilter
	CrossProjectRecordSort           = workitemquery.CrossProjectRecordSort
	CrossProjectRecordSharedCriteria = workitemquery.CrossProjectRecordSharedCriteria
	CrossProjectRecordTypeQuery      = workitemquery.CrossProjectRecordTypeQuery
	CrossProjectRecordTypeMapping    = workitemquery.CrossProjectRecordTypeMapping
	CrossProjectRecordOptionMapping  = workitemquery.CrossProjectRecordOptionMapping
	CrossProjectRecordFieldMapping   = workitemquery.CrossProjectRecordFieldMapping
	CrossRecordProjectQuery          = workitemquery.CrossRecordProjectQuery
	CrossProjectRecordQueryInput     = workitemquery.CrossProjectRecordQueryInput
	CrossProjectRecordQueryItem      = workitemquery.CrossProjectRecordQueryItem
	CrossRecordProjectRevision       = workitemquery.CrossRecordProjectRevision
	CrossProjectRecordQueryPage      = workitemquery.CrossProjectRecordQueryPage
	RecordExportInput                = workitemquery.RecordExportInput
	RecordExportResult               = workitemquery.RecordExportResult
)

func New(conn *sql.DB) *Service {
	return workitemproviders.NewQueryService(platformdb.NewTxManager(conn))
}

func MemberCaller(subject authz.Subject) Caller {
	return workitemquery.MemberCaller(subject)
}

func InstallationCaller(subject authz.Subject, tokenDigest [32]byte) Caller {
	return workitemquery.InstallationCaller(subject, tokenDigest)
}

// Package workitemqueryfixture connects integration tests and benchmarks to the
// production work-item query/export service without giving legacy packages a
// production dependency.
package workitemqueryfixture

import (
	"database/sql"

	queryworkitem "ones.local/backend/internal/app/query/workitem"
	"ones.local/backend/internal/kernel/authz"
	platformdb "ones.local/backend/internal/platform/db"
)

const (
	MaxCrossRecordProjects              = queryworkitem.MaxCrossRecordProjects
	MaxCrossProjectRecordSources        = queryworkitem.MaxCrossProjectRecordSources
	MaxCrossProjectRecordFieldMappings  = queryworkitem.MaxCrossProjectRecordFieldMappings
	MaxCrossProjectRecordOptionMappings = queryworkitem.MaxCrossProjectRecordOptionMappings
	MaxCrossProjectRecordTypeMappings   = queryworkitem.MaxCrossProjectRecordTypeMappings

	FormatCSV       = queryworkitem.FormatCSV
	FormatXLSX      = queryworkitem.FormatXLSX
	ContentTypeCSV  = queryworkitem.ContentTypeCSV
	ContentTypeXLSX = queryworkitem.ContentTypeXLSX
)

type (
	Service                          = queryworkitem.Service
	Caller                           = queryworkitem.Caller
	BusinessLineFilter               = queryworkitem.BusinessLineFilter
	RecordQueryFilter                = queryworkitem.RecordQueryFilter
	RecordFormulaSort                = queryworkitem.RecordFormulaSort
	ProjectViewReadRevision          = queryworkitem.ProjectViewReadRevision
	WorkItemRevision                 = queryworkitem.WorkItemRevision
	RecordQueryInput                 = queryworkitem.RecordQueryInput
	RecordHierarchyParent            = queryworkitem.RecordHierarchyParent
	RecordQueryItem                  = queryworkitem.RecordQueryItem
	RecordQueryPage                  = queryworkitem.RecordQueryPage
	PortableFilter                   = queryworkitem.PortableFilter
	CrossProjectRecordSort           = queryworkitem.CrossProjectRecordSort
	CrossProjectRecordSharedCriteria = queryworkitem.CrossProjectRecordSharedCriteria
	CrossProjectRecordTypeQuery      = queryworkitem.CrossProjectRecordTypeQuery
	CrossProjectRecordTypeMapping    = queryworkitem.CrossProjectRecordTypeMapping
	CrossProjectRecordOptionMapping  = queryworkitem.CrossProjectRecordOptionMapping
	CrossProjectRecordFieldMapping   = queryworkitem.CrossProjectRecordFieldMapping
	CrossRecordProjectQuery          = queryworkitem.CrossRecordProjectQuery
	CrossProjectRecordQueryInput     = queryworkitem.CrossProjectRecordQueryInput
	CrossProjectRecordQueryItem      = queryworkitem.CrossProjectRecordQueryItem
	CrossRecordProjectRevision       = queryworkitem.CrossRecordProjectRevision
	CrossProjectRecordQueryPage      = queryworkitem.CrossProjectRecordQueryPage
	RecordExportInput                = queryworkitem.RecordExportInput
	RecordExportResult               = queryworkitem.RecordExportResult
)

func New(conn *sql.DB) *Service {
	return queryworkitem.NewService(platformdb.NewTxManager(conn))
}

func MemberCaller(subject authz.Subject) Caller {
	return queryworkitem.MemberCaller(subject)
}

func InstallationCaller(subject authz.Subject, tokenDigest [32]byte) Caller {
	return queryworkitem.InstallationCaller(subject, tokenDigest)
}

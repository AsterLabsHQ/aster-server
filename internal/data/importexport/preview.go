package importexport

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
	importexportmodel "github.com/AsterLabsHQ/aster-server/internal/biz/importexport/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

func (s *Service) PreviewRecordImport(ctx context.Context, actor importexportbiz.Actor, projectID, importID string) (importexportbiz.RecordImportPreviewResult, error) {
	if err := s.collaborators.RejectAutomationExecution(ctx, actor); err != nil {
		return importexportbiz.RecordImportPreviewResult{}, err
	}
	if !configIdentifier.MatchString(projectID) {
		return importexportbiz.RecordImportPreviewResult{}, missing("project_not_found", "项目不存在或无法访问")
	}

	preview := func(tx *sql.Tx) (importexportbiz.RecordImportPreviewResult, error) {
		revision, err := s.collaborators.AuthorizeRecordForm(ctx, tx, actor, projectID)
		if err != nil {
			return importexportbiz.RecordImportPreviewResult{}, err
		}
		if revision == 0 {
			return importexportbiz.RecordImportPreviewResult{}, conflict("project_unpublished", "项目尚未发布工作项配置")
		}
		row, err := loadRecordImportSessionRow(ctx, tx, actor.TenantID(), projectID, importID, false)
		if err != nil {
			return importexportbiz.RecordImportPreviewResult{}, err
		}
		if !sessionActorMatches(actor, row.actorMemberID, row.actorInstallationID) {
			return importexportbiz.RecordImportPreviewResult{}, recordImportNotFound()
		}
		if row.session.Status != RecordImportStatusPending || row.session.QueuedAt != nil {
			return importexportbiz.RecordImportPreviewResult{}, recordImportNotEditable()
		}

		access, err := s.collaborators.LoadAccess(ctx, tx, actor, projectID)
		if err != nil {
			return importexportbiz.RecordImportPreviewResult{}, err
		}
		if err := checkImportTypeAccess(ctx, access, row.session.Mode, row.session.TypeID); err != nil {
			return importexportbiz.RecordImportPreviewResult{}, err
		}
		schema, err := s.loadRecordImportSchemaContext(ctx, actor, access, revision, row.session.Mode, row.session.TypeID)
		if err != nil {
			return importexportbiz.RecordImportPreviewResult{}, err
		}

		source, err := resolveRecordImportSource(row.session.SourceFormat)
		if err != nil {
			return importexportbiz.RecordImportPreviewResult{}, err
		}
		schema.date1904 = row.session.Date1904
		columns := source.EvaluateMappings(schema, row.session.Columns)
		columnErrors := recordImportMappingErrors(row.session.Mode, columns)

		members, err := s.loadRecordImportMemberDirectory(ctx, tx, actor.TenantID(), projectID)
		if err != nil {
			return importexportbiz.RecordImportPreviewResult{}, err
		}
		if row.session.Mode == importexportbiz.RecordImportModeUpdate {
			return s.previewUpdateRecordImportTx(ctx, tx, actor, projectID, importID, revision, row, access, source, schema, columns, columnErrors, members)
		}
		checker := s.newRecordImportPreviewChecker(tx, actor, projectID, access)
		selfHierarchyRel := schema.selfHierarchyRelation()

		rowNumbers := make([]int, 0, row.session.TotalRows)
		parentRowRefs := make(map[int]int)
		existingParentDepths := make(map[int]int)
		hasOwnErrors := make(map[int]bool)
		rowErrorsByRow := make(map[int][]importexportbiz.RecordImportRowError)
		// Track projected incoming/outgoing links to existing records across rows for SourceMax/TargetMax checks.
		batchPeerLinkCounts := make(map[string]int)

		lastRowIndex := 0
		for {
			batch, err := loadPreviewRows(ctx, tx, actor.TenantID(), projectID, importID, lastRowIndex)
			if err != nil {
				return importexportbiz.RecordImportPreviewResult{}, err
			}
			if len(batch) == 0 {
				break
			}
			for _, item := range batch {
				lastRowIndex = item.rowIndex
				rowNumbers = append(rowNumbers, item.rowNumber)

				parsed := source.ParseRow(schema, columns, members, item.rowNumber, item.rawCells)
				if parsed.parentRowRef != 0 {
					if !schema.kind.IsTask && selfHierarchyRel != nil && !access.Admin {
						// A parent created by an earlier row already exists when this row runs.
						parsed.addErr(importexportbiz.ImportColParent, recordHierarchyWriteForbidden())
					} else {
						parentRowRefs[item.rowNumber] = parsed.parentRowRef
					}
				}

				var matchedHierarchyRel *Relation
				var pendingPeerCountKeys []string
				if parsed.parentRecordID != "" {
					parentRec, visible, err := checker.loadVisibleLocalRecord(ctx, parsed.parentRecordID)
					if err != nil {
						return importexportbiz.RecordImportPreviewResult{}, err
					}
					if !visible {
						parsed.addError(importexportbiz.ImportColParent, "record_not_found", "工作项不存在或无法访问")
					} else if schema.kind.IsTask {
						// Task ownership does not use the configured hierarchy limit.
						// Count the known owner edge when checking this file's graph.
						existingParentDepths[item.rowNumber] = 1
					} else {
						for i := range schema.hierarchyRelations {
							if schema.hierarchyRelations[i].SourceTypeID == parentRec.TypeID {
								relCopy := schema.hierarchyRelations[i]
								matchedHierarchyRel = &relCopy
								break
							}
						}
						capacity := recordLinkCapacity{targetKnown: true}
						switch {
						case matchedHierarchyRel == nil:
							parsed.addError(importexportbiz.ImportColParent, "invalid_hierarchy_parent_type", "父工作项类型不符合当前类型的层级关系配置")
						case !access.Admin && !capacity.covers(*matchedHierarchyRel):
							parsed.addErr(importexportbiz.ImportColParent, recordHierarchyWriteForbidden())
						default:
							parentDepth, err := checker.hierarchyAncestorDepth(ctx, parentRec.ID)
							if err != nil {
								return importexportbiz.RecordImportPreviewResult{}, err
							}
							if parentDepth+1 > maxRecordHierarchyDepth {
								parsed.addError(importexportbiz.ImportColParent, "record_hierarchy_too_deep", "父子关系最多支持 10 层父子链接")
							} else {
								existingParentDepths[item.rowNumber] = parentDepth + 1
							}
							if matchedHierarchyRel.SourceMax != nil {
								existing, err := checker.existingRelationCount(ctx, matchedHierarchyRel.ID, "source", parentRec.ID)
								if err != nil {
									return importexportbiz.RecordImportPreviewResult{}, err
								}
								countKey := matchedHierarchyRel.ID + ":source:" + parentRec.ID
								if existing+batchPeerLinkCounts[countKey]+1 > *matchedHierarchyRel.SourceMax {
									parsed.addError(importexportbiz.ImportColParent, "relation_limit", "此关系的关联数量已达到上限")
								} else {
									pendingPeerCountKeys = append(pendingPeerCountKeys, countKey)
								}
							}
							parsed.input.InitialLinks = append(parsed.input.InitialLinks, CreateRecordInitialLink{
								RelationID: matchedHierarchyRel.ID,
								Direction:  "reverse",
								RecordID:   parentRec.ID,
							})
						}
					}
				}

				// Validate intra-project relations.
				rowRelCounts := make(map[string]int)
				for _, link := range parsed.relations {
					relation := link.Relation
					forward := link.Direction == "forward"
					rowLimit, peerLimit := relation.TargetMax, relation.SourceMax
					peerType, peerSide := relation.SourceTypeID, "source"
					if forward {
						rowLimit, peerLimit = relation.SourceMax, relation.TargetMax
						peerType, peerSide = relation.TargetTypeID, "target"
					}
					rowRelKey := relation.ID + ":" + link.Direction
					rowRelCounts[rowRelKey]++
					if rowLimit != nil && rowRelCounts[rowRelKey] > *rowLimit {
						parsed.addError(link.ColumnID, "relation_limit", "此关系的关联数量已达到上限")
						continue
					}
					peerRec, visible, err := checker.loadVisibleLocalRecord(ctx, link.TargetRecordID)
					if err != nil {
						return importexportbiz.RecordImportPreviewResult{}, err
					}
					if !visible {
						parsed.addError(link.ColumnID, "record_not_found", "工作项不存在或无法访问")
						continue
					}
					if peerRec.TypeID != peerType {
						parsed.addError(link.ColumnID, "invalid_link_type", "工作项类型与关系定义不匹配")
						continue
					}
					if forward && !checkRelationTargetFilterMatch(peerRec.Values, relation) {
						parsed.addError(link.ColumnID, "invalid_link_category", "目标工作项的分类与关系定义不匹配")
						continue
					}
					capacity := recordLinkCapacity{sourceKnown: forward, targetKnown: !forward}
					if !access.Admin && !capacity.covers(relation) {
						parsed.addErr(link.ColumnID, recordLinkCapacityForbidden())
						continue
					}
					if peerLimit != nil {
						existing, err := checker.existingRelationCount(ctx, relation.ID, peerSide, peerRec.ID)
						if err != nil {
							return importexportbiz.RecordImportPreviewResult{}, err
						}
						countKey := relation.ID + ":" + peerSide + ":" + peerRec.ID
						if existing+batchPeerLinkCounts[countKey]+1 > *peerLimit {
							parsed.addError(link.ColumnID, "relation_limit", "此关系的关联数量已达到上限")
						} else {
							pendingPeerCountKeys = append(pendingPeerCountKeys, countKey)
						}
					}
				}

				// Validate cross-space field targets (visibility + endpoint type).
				for _, csLink := range parsed.crossSpaceLinks {
					if err := checker.validateCrossSpaceTarget(ctx, csLink); err != nil {
						var domain *Error
						if !errors.As(err, &domain) || domain.Status < 400 || domain.Status >= 500 {
							return importexportbiz.RecordImportPreviewResult{}, err
						}
						parsed.addErr(csLink.ColumnID, err)
					}
				}

				// Check required title and required fields with column-level attribution.
				if !parsed.erroredColumns[importexportbiz.ImportColTitle] && parsed.input.Title == "" {
					parsed.addError(importexportbiz.ImportColTitle, "invalid_title", "标题应为 1 至 200 个字符")
				}
				mergedValues := applyImportFieldDefaults(parsed.input.Values, schema.kind)
				if err := checkImportRequiredFields(ctx, access, revision, schema, mergedValues, &parsed); err != nil {
					return importexportbiz.RecordImportPreviewResult{}, err
				}

				// Check target filter rules where the new work item is the target endpoint.
				if matchedHierarchyRel != nil && !checkRelationTargetFilterMatch(mergedValues, *matchedHierarchyRel) {
					parsed.addError(importexportbiz.ImportColParent, "invalid_link_category", "目标工作项的分类与关系定义不匹配")
				}
				if parentRowRefs[item.rowNumber] != 0 && selfHierarchyRel != nil && !checkRelationTargetFilterMatch(mergedValues, *selfHierarchyRel) {
					parsed.addError(importexportbiz.ImportColParent, "invalid_link_category", "目标工作项的分类与关系定义不匹配")
				}
				for _, link := range parsed.relations {
					if link.Direction == "reverse" && !parsed.erroredColumns[link.ColumnID] && !checkRelationTargetFilterMatch(mergedValues, link.Relation) {
						parsed.addError(link.ColumnID, "invalid_link_category", "目标工作项的分类与关系定义不匹配")
					}
				}

				// Run the exact shared CreateWorkItem normalization + preparation pipeline.
				if len(parsed.errors) == 0 {
					record, err := access.PrepareCreation(ctx, revision, parsed.input)
					if err != nil {
						var domain *Error
						if !errors.As(err, &domain) || domain.Status < 400 || domain.Status >= 500 {
							return importexportbiz.RecordImportPreviewResult{}, err
						}
						parsed.addErr(mapPrepareErrorColumn(err), err)
					} else if !access.Admin && schema.kind.HasVisibilityRules {
						if err := access.CheckProspectiveAudience(ctx, record); err != nil {
							var domain *Error
							if !errors.As(err, &domain) || domain.Status < 400 || domain.Status >= 500 {
								return importexportbiz.RecordImportPreviewResult{}, err
							}
							parsed.addErr("", err)
						}
					}
				}

				if len(parsed.errors) > 0 {
					hasOwnErrors[item.rowNumber] = true
					rowErrorsByRow[item.rowNumber] = parsed.errors
				} else {
					for _, key := range pendingPeerCountKeys {
						batchPeerLinkCounts[key]++
					}
				}
			}
			if len(batch) < recordImportReadBatchSize {
				break
			}
		}

		// Validate #rowNumber parent references, cycles, depth, and cascading parent errors.
		var selfSourceMax *int
		if selfHierarchyRel != nil {
			selfSourceMax = selfHierarchyRel.SourceMax
		}
		parentGraph := validateRecordImportParentGraph(recordImportParentGraphInput{
			RowNumbers:           rowNumbers,
			ParentRowRefs:        parentRowRefs,
			ExistingParentDepths: existingParentDepths,
			HasOwnErrors:         hasOwnErrors,
			AllowSelfRowParent:   schema.kind.IsTask || selfHierarchyRel != nil,
			SelfParentSourceMax:  selfSourceMax,
			MaxDepth:             maxRecordHierarchyDepth,
		})
		for r, errs := range parentGraph.Errors {
			rowErrorsByRow[r] = append(rowErrorsByRow[r], errs...)
		}

		// Lock the session before its rows. A concurrent edit restarts the entire snapshot.
		if _, err := loadRecordImportSessionRow(ctx, tx, actor.TenantID(), projectID, importID, true); err != nil {
			return importexportbiz.RecordImportPreviewResult{}, err
		}
		allRowErrors := make([]importexportbiz.RecordImportRowError, 0)
		validRows := 0
		errorRows := 0
		updates := make([]previewRowUpdatePayload, 0, recordImportInsertBatchSize)
		for _, r := range rowNumbers {
			errs := rowErrorsByRow[r]
			rowValid := len(errs) == 0 && len(columnErrors) == 0
			if len(errs) > 0 {
				allRowErrors = append(allRowErrors, errs...)
			}
			if rowValid {
				validRows++
			} else {
				errorRows++
			}
			updates = append(updates, previewRowUpdatePayload{
				RowNumber:       r,
				PreviewValid:    rowValid,
				PreviewErrors:   storedPreviewErrors(errs, false),
				ParentRowNumber: parentGraph.ValidRowLinks[r],
			})
			if len(updates) >= recordImportInsertBatchSize {
				if err := updateRecordImportRowPreviewBatch(ctx, tx, actor.TenantID(), projectID, importID, updates); err != nil {
					return importexportbiz.RecordImportPreviewResult{}, err
				}
				updates = updates[:0]
			}
		}
		if err := updateRecordImportRowPreviewBatch(ctx, tx, actor.TenantID(), projectID, importID, updates); err != nil {
			return importexportbiz.RecordImportPreviewResult{}, err
		}

		var previewHash string
		if len(columnErrors) == 0 && validRows > 0 {
			previewHash, err = computeRecordImportPreviewHash(
				actor.TenantID(), projectID, importID, actor, row.session.Mode, row.session.TypeID,
				revision, row.session.MappingRevision, columns, len(rowNumbers), validRows, 0, 0, errorRows, nil,
			)
			if err != nil {
				return importexportbiz.RecordImportPreviewResult{}, err
			}
		}

		columnsJSON, err := json.Marshal(columns)
		if err != nil {
			return importexportbiz.RecordImportPreviewResult{}, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE record_import_sessions
		SET columns = $4::jsonb,
			valid_rows = $5,
			error_rows = $6,
			preview_hash = NULLIF($7, ''),
			preview_config_revision = $8,
			preview_mapping_revision = $9,
			previewed_at = clock_timestamp(),
			updated_at = GREATEST(updated_at, clock_timestamp())
		WHERE tenant_id = $1 AND project_id = $2 AND id = $3::uuid`,
			actor.TenantID(), projectID, importID, string(columnsJSON), validRows, errorRows,
			previewHash, revision, row.session.MappingRevision); err != nil {
			return importexportbiz.RecordImportPreviewResult{}, err
		}

		visibleColumns := projectRecordImportColumns(source, schema, row.session.HeaderMode, columns, nil)
		columnErrors = recordImportMappingErrors(row.session.Mode, visibleColumns)
		return importexportbiz.RecordImportPreviewResult{
			ImportID:        importID,
			ConfigRevision:  revision,
			MappingRevision: row.session.MappingRevision,
			TotalRows:       len(rowNumbers),
			CreatableRows:   validRows,
			ErrorRows:       errorRows,
			Columns:         visibleColumns,
			ColumnErrors:    columnErrors,
			RowErrors:       allRowErrors,
			PreviewHash:     previewHash,
		}, nil
	}
	var result importexportbiz.RecordImportPreviewResult
	err := s.tx.WithRetry(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead}, platformdb.DefaultRetryPolicy(), func(tx *sql.Tx) error {
		var err error
		result, err = preview(tx)
		return err
	})
	if err != nil {
		return importexportbiz.RecordImportPreviewResult{}, err
	}
	return result, nil
}

func loadPreviewRows(ctx context.Context, tx *sql.Tx, tenantID, projectID, importID string, after int) ([]queuedImportRow, error) {
	rows, err := tx.QueryContext(ctx, `SELECT row_number, row_index, raw_cells
		FROM record_import_rows
		WHERE tenant_id = $1 AND project_id = $2 AND import_id = $3::uuid AND row_index > $4
		ORDER BY row_index ASC
		LIMIT $5`, tenantID, projectID, importID, after, recordImportReadBatchSize)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(r scanner) (queuedImportRow, error) {
		var item queuedImportRow
		var rawJSON []byte
		if err := r.Scan(&item.rowNumber, &item.rowIndex, &rawJSON); err != nil {
			return queuedImportRow{}, err
		}
		err := json.Unmarshal(rawJSON, &item.rawCells)
		return item, err
	})
}

// Resolve identifiers before parsing editable cells so exported values can be compared losslessly.
func loadImportUpdateBatch(ctx context.Context, access recordAccess, idCol importexportbiz.RecordImportColumn,
	members recordImportMemberDirectory, rows []queuedImportRow,
) (importexportmodel.UpdateBatch, error) {
	inputs := make([]UpdateRecordInput, len(rows))
	for i, row := range rows {
		if row.previewValid.Valid && !row.previewValid.Bool {
			continue
		}
		// ParseRow reports invalid identifiers with their other cell errors.
		if input, err := parseUpdateIdentifier(idCol, row.rawCells); err == nil {
			inputs[i] = input
		}
	}
	batch, err := access.LoadUpdateBatch(ctx, inputs, members.byID)
	if err != nil {
		return importexportmodel.UpdateBatch{}, err
	}
	for i, input := range inputs {
		id := input.RecordID
		if id == "" {
			id = batch.Codes[input.DisplayCode]
		}
		if current, ok := batch.Records[id]; ok {
			rows[i].current = &current
		}
	}
	return batch, nil
}

// Resolve all cell values before checking the proposed audiences. Keep the
// input positions so duplicate targets and invalid rows retain their errors.
func prepareImportUpdates(ctx context.Context, targets importexportmodel.UpdateBatch, revision int64, source recordImportSource,
	schema recordImportSchemaContext, columns []importexportbiz.RecordImportColumn, members recordImportMemberDirectory, rows []queuedImportRow,
) error {
	var inputs []UpdateRecordInput
	var positions []int
	for i := range rows {
		item := &rows[i]
		if item.previewValid.Valid && !item.previewValid.Bool {
			continue
		}
		schema.current = item.current
		item.parsed = source.ParseRow(schema, columns, members, item.rowNumber, item.rawCells)
		if item.current == nil || len(item.parsed.errors) > 0 {
			continue
		}
		item.parsed.updateInput.RecordID = item.current.ID
		inputs = append(inputs, item.parsed.updateInput)
		positions = append(positions, i)
	}
	if len(inputs) == 0 {
		return nil
	}
	results, err := targets.PrepareUpdates(ctx, revision, inputs)
	if err != nil {
		return err
	}
	if len(results) != len(positions) {
		return errors.New("incomplete import update decisions")
	}
	for i, pos := range positions {
		rows[pos].prepared = results[i]
	}
	return nil
}

func (s *Service) previewUpdateRecordImportTx(ctx context.Context, tx *sql.Tx, actor importexportbiz.Actor,
	projectID, importID string, revision int64, row recordImportSessionRow, access recordAccess,
	source recordImportSource, schema recordImportSchemaContext, columns, columnErrors []importexportbiz.RecordImportColumn,
	members recordImportMemberDirectory,
) (importexportbiz.RecordImportPreviewResult, error) {
	idCol, hasIDCol := findUpdateIdentifierColumn(columns)
	schema.csv = row.session.FileFormat == importexportbiz.RecordImportFormatCSV
	updates := make([]previewRowUpdatePayload, 0, row.session.TotalRows)
	rowChanged := make(map[int]bool)
	targetCount := make(map[string]int)
	lastRowIndex := 0
	for {
		batch, err := loadPreviewRows(ctx, tx, actor.TenantID(), projectID, importID, lastRowIndex)
		if err != nil {
			return importexportbiz.RecordImportPreviewResult{}, err
		}
		if len(batch) == 0 {
			break
		}
		var targets importexportmodel.UpdateBatch
		if hasIDCol {
			targets, err = loadImportUpdateBatch(ctx, access, idCol, members, batch)
			if err != nil {
				return importexportbiz.RecordImportPreviewResult{}, err
			}
		}
		if err := prepareImportUpdates(ctx, targets, revision, source, schema, columns, members, batch); err != nil {
			return importexportbiz.RecordImportPreviewResult{}, err
		}
		for _, item := range batch {
			lastRowIndex = item.rowIndex
			parsed := item.parsed
			update := previewRowUpdatePayload{RowNumber: item.rowNumber}
			inputOnly := len(parsed.errors) > 0 && item.current != nil
			if hasIDCol && !parsed.erroredColumns[idCol.Target] {
				if item.current == nil {
					parsed.addErr(idCol.Target, invisibleRecord())
				} else {
					update.PreviewTargetID = item.current.ID
					targetCount[item.current.ID]++
					if len(parsed.errors) == 0 {
						result := item.prepared
						if err := result.Rejected; err != nil {
							parsed.addErr(mapUpdateErrorColumn(err, idCol.Target), err)
						} else {
							update.PreviewDigest = result.Digest
							rowChanged[item.rowNumber] = result.Changed
						}
					}
				}
			}
			update.PreviewErrors = storedPreviewErrors(parsed.errors, inputOnly)
			updates = append(updates, update)
		}
		if len(batch) < recordImportReadBatchSize {
			break
		}
	}

	allRowErrors := make([]importexportbiz.RecordImportRowError, 0)
	digests := make([]string, len(updates))
	var updatableRows, unchangedRows, errorRows int
	for i := range updates {
		update := &updates[i]
		if targetCount[update.PreviewTargetID] > 1 {
			duplicate := importexportbiz.RecordImportRowError{
				RowNumber: update.RowNumber,
				Column:    idCol.Target,
				Code:      "duplicate_import_record",
				Message:   "导入文件中存在多行指向同一工作项",
			}
			update.PreviewErrors = append(update.PreviewErrors, storedPreviewError{RecordImportRowError: duplicate})
		}
		for _, issue := range update.PreviewErrors {
			allRowErrors = append(allRowErrors, issue.RecordImportRowError)
		}
		digests[i] = update.PreviewDigest
		update.PreviewValid = len(update.PreviewErrors) == 0 && len(columnErrors) == 0 && update.PreviewDigest != ""
		switch {
		case !update.PreviewValid:
			errorRows++
		case rowChanged[update.RowNumber]:
			updatableRows++
		default:
			unchangedRows++
		}
	}
	if _, err := loadRecordImportSessionRow(ctx, tx, actor.TenantID(), projectID, importID, true); err != nil {
		return importexportbiz.RecordImportPreviewResult{}, err
	}
	for start := 0; start < len(updates); start += recordImportInsertBatchSize {
		batch := updates[start:min(start+recordImportInsertBatchSize, len(updates))]
		if err := updateRecordImportRowPreviewBatch(ctx, tx, actor.TenantID(), projectID, importID, batch); err != nil {
			return importexportbiz.RecordImportPreviewResult{}, err
		}
	}

	validRows := updatableRows + unchangedRows
	var previewHash string
	if len(columnErrors) == 0 && validRows > 0 {
		var err error
		previewHash, err = computeRecordImportPreviewHash(
			actor.TenantID(), projectID, importID, actor, row.session.Mode, row.session.TypeID,
			revision, row.session.MappingRevision, columns, len(updates), 0, updatableRows, unchangedRows, errorRows, digests,
		)
		if err != nil {
			return importexportbiz.RecordImportPreviewResult{}, err
		}
	}

	columnsJSON, err := json.Marshal(columns)
	if err != nil {
		return importexportbiz.RecordImportPreviewResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE record_import_sessions
	SET columns = $4::jsonb,
		valid_rows = $5,
		error_rows = $6,
		preview_hash = NULLIF($7, ''),
		preview_config_revision = $8,
		preview_mapping_revision = $9,
		previewed_at = clock_timestamp(),
		updated_at = GREATEST(updated_at, clock_timestamp())
	WHERE tenant_id = $1 AND project_id = $2 AND id = $3::uuid`,
		actor.TenantID(), projectID, importID, string(columnsJSON), validRows, errorRows,
		previewHash, revision, row.session.MappingRevision); err != nil {
		return importexportbiz.RecordImportPreviewResult{}, err
	}

	visibleColumns := projectRecordImportColumns(source, schema, row.session.HeaderMode, columns, nil)
	columnErrors = recordImportMappingErrors(row.session.Mode, visibleColumns)
	return importexportbiz.RecordImportPreviewResult{
		ImportID:        importID,
		ConfigRevision:  revision,
		MappingRevision: row.session.MappingRevision,
		TotalRows:       len(updates),
		CreatableRows:   0,
		UpdatableRows:   updatableRows,
		UnchangedRows:   unchangedRows,
		ErrorRows:       errorRows,
		Columns:         visibleColumns,
		ColumnErrors:    columnErrors,
		RowErrors:       allRowErrors,
		PreviewHash:     previewHash,
	}, nil
}

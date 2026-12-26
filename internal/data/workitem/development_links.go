package workitem

import (
	"context"
	"database/sql"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

const (
	developmentLinkAddedEvent   = "work_item.development_link_added"
	developmentLinkUpdatedEvent = "work_item.development_link_updated"
	developmentLinkRemovedEvent = "work_item.development_link_removed"

	developmentLinkColumns = `id::text,record_id::text,kind,url,title,COALESCE(state,''),created_at,updated_at`
)

func scanDevelopmentLink(row scanner) (workitembiz.DevelopmentLink, error) {
	var link workitembiz.DevelopmentLink
	err := row.Scan(&link.ID, &link.RecordID, &link.Kind, &link.URL, &link.Title, &link.State, &link.CreatedAt, &link.UpdatedAt)
	link.CreatedAt, link.UpdatedAt = link.CreatedAt.UTC(), link.UpdatedAt.UTC()
	return link, err
}

// DevelopmentLinks lists the branches, commits and pull requests of recordID.
func (s *Service) DevelopmentLinks(ctx context.Context, actor workitembiz.Actor, projectID, recordID string) ([]workitembiz.DevelopmentLink, error) {
	links := []workitembiz.DevelopmentLink{}
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, _, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "development_link.read")
		if err != nil {
			return err
		}
		// Applications read active work items only.
		if err := access.requireRecordVisibility(ctx, recordID, actor.IsApplication()); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+developmentLinkColumns+` FROM record_development_links
			WHERE (tenant_id,project_id,record_id)=($1,$2,$3::uuid) ORDER BY updated_at DESC,id DESC`,
			actor.TenantID(), projectID, recordID)
		items, err := scanRows(rows, err, scanDevelopmentLink)
		links = append(links, items...)
		return err
	})
	return links, err
}

// Reports of a code host may run at the same time, so they share the project lock.
func (s *Service) writeDevelopmentLinks(ctx context.Context, actor workitembiz.Actor, projectID string, write func(recordAccess) error) error {
	return s.writeOrdinaryProjectRecord(ctx, actor, projectID, applicationScopeWorkItemsWrite, true, func(tx *sql.Tx, _ int64) error {
		if _, err := recordAuthorizationContext(tx, actor, projectID, "development_link.write"); err != nil {
			return err
		}
		access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		return write(access)
	})
}

// lockDevelopmentLinkRecord hides archived work items like those the caller cannot see.
func (access recordAccess) lockDevelopmentLinkRecord(ctx context.Context, recordID string) error {
	if err := access.lockOrdinaryRecordWrite(ctx, recordID); err != nil {
		return err
	}
	return access.requireRecordVisibility(ctx, recordID, true)
}

func (s *Service) appendDevelopmentLinkEvent(ctx context.Context, access recordAccess, eventType string, link workitembiz.DevelopmentLink) error {
	return s.appendProjectEvent(ctx, access.tx, access.actor, access.projectID, eventType,
		ProjectEventResource{Type: "record_development_link", ID: link.ID},
		map[string]string{"recordId": link.RecordID, "kind": link.Kind, "url": link.URL})
}

// ReportDevelopmentLink adds the link to the named work items and refreshes it
// on every other work item of the project that already has the address.
func (s *Service) ReportDevelopmentLink(ctx context.Context, actor workitembiz.Actor, projectID string, input workitembiz.DevelopmentLinkInput) (workitembiz.DevelopmentLinkReport, error) {
	input, err := input.Normalize()
	if err != nil {
		return workitembiz.DevelopmentLinkReport{}, err
	}
	var report workitembiz.DevelopmentLinkReport
	err = s.writeDevelopmentLinks(ctx, actor, projectID, func(access recordAccess) error {
		report = workitembiz.DevelopmentLinkReport{Items: []workitembiz.DevelopmentLink{}, Rejections: []workitembiz.DevelopmentLinkRejection{}}
		codes, err := access.findRecordCodes(ctx, input.DisplayCodes)
		if err != nil {
			return err
		}
		// A fixed order keeps two reports on the same work items from blocking each other.
		candidates := slices.Clone(input.RecordIDs)
		for _, id := range codes {
			candidates = append(candidates, id)
		}
		slices.Sort(candidates)
		candidates = slices.Compact(candidates)
		outcome := make(map[string]string, len(candidates))
		for _, id := range candidates {
			outcome[id] = ""
			if err := access.lockDevelopmentLinkRecord(ctx, id); errs.HasCode(err, "record_not_found") {
				outcome[id] = "record_not_found"
			} else if err != nil {
				return err
			}
		}
		links, err := s.refreshDevelopmentLink(ctx, access, input)
		if err != nil {
			return err
		}
		for _, id := range candidates {
			if _, exists := links[id]; exists || outcome[id] != "" {
				continue
			}
			link, added, err := s.insertDevelopmentLink(ctx, access, id, input)
			if err != nil {
				return err
			}
			if added {
				links[id] = link
			} else {
				outcome[id] = "development_link_limit"
			}
		}
		returned := make(map[string]bool, len(candidates))
		collect := func(id string, rejection workitembiz.DevelopmentLinkRejection) {
			rejection.Code = "record_not_found"
			if id != "" {
				rejection.Code = outcome[id]
			}
			if rejection.Code != "" {
				report.Rejections = append(report.Rejections, rejection)
			} else if !returned[id] {
				returned[id] = true
				report.Items = append(report.Items, links[id])
			}
		}
		for _, code := range input.DisplayCodes {
			collect(codes[code], workitembiz.DevelopmentLinkRejection{DisplayCode: code})
		}
		for _, id := range input.RecordIDs {
			collect(id, workitembiz.DevelopmentLinkRejection{RecordID: id})
		}
		return nil
	})
	return report, err
}

// findRecordCodes returns the work item of each code that exists. The caller checks visibility.
func (access recordAccess) findRecordCodes(ctx context.Context, codes []string) (map[string]string, error) {
	var texts, prefixes []string
	var numbers []int64
	for _, code := range codes {
		if prefix, number, ok := workitemmodel.ParseDisplayCode(code); ok {
			texts, prefixes, numbers = append(texts, code), append(prefixes, prefix), append(numbers, number)
		}
	}
	found := make(map[string]string, len(texts))
	if len(texts) == 0 {
		return found, nil
	}
	rows, err := access.tx.QueryContext(ctx, `SELECT code.text,r.id::text
		FROM unnest($3::text[],$4::text[],$5::bigint[]) AS code(text,prefix,number)
		JOIN project_record_number_series series ON (series.tenant_id,series.project_id,series.prefix)=($1,$2,code.prefix)
		JOIN records r ON (r.tenant_id,r.project_id,r.number_series_id,r.record_number)=($1,$2,series.id,code.number)`,
		access.actor.TenantID(), access.projectID, texts, prefixes, numbers)
	_, err = scanRows(rows, err, func(row scanner) (struct{}, error) {
		var code, id string
		err := row.Scan(&code, &id)
		found[code] = id
		return struct{}{}, err
	})
	return found, err
}

// refreshDevelopmentLink returns the links that have the address, by work item.
func (s *Service) refreshDevelopmentLink(ctx context.Context, access recordAccess, input workitembiz.DevelopmentLinkInput) (map[string]workitembiz.DevelopmentLink, error) {
	rows, err := access.tx.QueryContext(ctx, `SELECT `+developmentLinkColumns+` FROM record_development_links
		WHERE (tenant_id,project_id,url)=($1,$2,$3) ORDER BY record_id FOR UPDATE`,
		access.actor.TenantID(), access.projectID, input.URL)
	existing, err := scanRows(rows, err, scanDevelopmentLink)
	if err != nil {
		return nil, err
	}
	links := make(map[string]workitembiz.DevelopmentLink, len(existing))
	for _, link := range existing {
		if link.Kind != input.Kind || link.Title != input.Title || link.State != input.State {
			link, err = scanDevelopmentLink(access.tx.QueryRowContext(ctx, `UPDATE record_development_links
				SET kind=$5,title=$6,state=NULLIF($7,''),updated_at=GREATEST(updated_at,statement_timestamp())
				WHERE (tenant_id,project_id,record_id,id)=($1,$2,$3::uuid,$4::uuid) RETURNING `+developmentLinkColumns,
				access.actor.TenantID(), access.projectID, link.RecordID, link.ID, input.Kind, input.Title, input.State))
			if err != nil {
				return nil, err
			}
			if err := s.appendDevelopmentLinkEvent(ctx, access, developmentLinkUpdatedEvent, link); err != nil {
				return nil, err
			}
		}
		links[link.RecordID] = link
	}
	return links, nil
}

// insertDevelopmentLink returns false when the work item has no room. The
// caller holds the lock of the work item, which serializes the count.
func (s *Service) insertDevelopmentLink(ctx context.Context, access recordAccess, recordID string, input workitembiz.DevelopmentLinkInput) (workitembiz.DevelopmentLink, bool, error) {
	none := workitembiz.DevelopmentLink{}
	var count int
	if err := access.tx.QueryRowContext(ctx, `SELECT count(*) FROM record_development_links
		WHERE (tenant_id,project_id,record_id)=($1,$2,$3::uuid)`, access.actor.TenantID(), access.projectID, recordID).Scan(&count); err != nil {
		return none, false, err
	}
	if count >= workitemmodel.DevelopmentLinkLimit {
		return none, false, nil
	}
	id, err := newSystemID()
	if err != nil {
		return none, false, err
	}
	link, err := scanDevelopmentLink(access.tx.QueryRowContext(ctx, `INSERT INTO record_development_links
		(tenant_id,project_id,record_id,id,kind,url,title,state) VALUES ($1,$2,$3::uuid,$4::uuid,$5,$6,$7,NULLIF($8,''))
		RETURNING `+developmentLinkColumns, access.actor.TenantID(), access.projectID, recordID, id, input.Kind, input.URL, input.Title, input.State))
	if err != nil {
		return none, false, err
	}
	return link, true, s.appendDevelopmentLinkEvent(ctx, access, developmentLinkAddedEvent, link)
}

// DeleteDevelopmentLink removes the link from one work item. Repeating it changes nothing.
func (s *Service) DeleteDevelopmentLink(ctx context.Context, actor workitembiz.Actor, projectID, recordID, linkID string) error {
	return s.writeDevelopmentLinks(ctx, actor, projectID, func(access recordAccess) error {
		if err := access.lockDevelopmentLinkRecord(ctx, recordID); err != nil {
			return err
		}
		rows, err := access.tx.QueryContext(ctx, `DELETE FROM record_development_links
			WHERE (tenant_id,project_id,record_id,id)=($1,$2,$3::uuid,$4::uuid) RETURNING `+developmentLinkColumns,
			actor.TenantID(), projectID, recordID, linkID)
		removed, err := scanRows(rows, err, scanDevelopmentLink)
		if err != nil || len(removed) == 0 {
			return err
		}
		return s.appendDevelopmentLinkEvent(ctx, access, developmentLinkRemovedEvent, removed[0])
	})
}

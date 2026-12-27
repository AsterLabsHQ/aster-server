package event

import (
	"encoding/json"
	"errors"
	"slices"
)

// Access can remove references from a snapshot, never supply their values.
// A reader supplies only the permissions of the current type and fields.
type Access struct {
	Owner    bool     `json:"owner"`
	Previous bool     `json:"previous"`
	Fields   []string `json:"fields"`
	Dropped  []string `json:"dropped"`
}

func (t TypeFacts) publicFields() []string {
	var ids []string
	for id := range t.Fields {
		if t.publicField(id) {
			ids = append(ids, id)
		}
	}
	return ids
}

func (a Access) narrow(e *SubscriptionEvent) bool {
	switch e.Type {
	case "work_item.created":
		if !a.Owner {
			delete(e.Data, "ownerId")
		}
	case "work_item.updated":
		changed := e.keepFields("fieldIds", a.Fields)
		return changed || string(e.Data["titleChanged"]) == "true"
	case RecordTypeChangedEvent:
		e.keepFields("fieldIds", a.Fields)
		if !a.Previous {
			delete(e.Data, "previousTypeId")
			delete(e.Data, "previousWorkflowId")
			delete(e.Data, "previousStatus")
			a.Dropped = nil
		}
		e.keepFields("droppedFieldIds", a.Dropped)
	}
	return true
}

func (e SubscriptionEvent) keepFields(key string, allowed []string) bool {
	public := make(map[string]bool, len(allowed))
	for _, id := range allowed {
		public[id] = true
	}
	var ids []string
	visible := []string{}
	if json.Unmarshal(e.Data[key], &ids) == nil {
		for _, id := range ids {
			if public[id] {
				visible = append(visible, id)
			}
		}
	}
	e.Data[key], _ = json.Marshal(visible)
	return len(visible) > 0
}

// ReadSnapshot verifies the stored envelope against its outbox key. It does
// not reconstruct an event from the audit entry or the private payload.
func ReadSnapshot(payload []byte, tenantID, projectID, id, eventType string) (SubscriptionEvent, error) {
	var e SubscriptionEvent
	if err := json.Unmarshal(payload, &e); err != nil {
		return SubscriptionEvent{}, errors.New("invalid customer snapshot")
	}
	def, ok := subscriptionEventTypes[eventType]
	if !ok || e.ID != id || e.Type != eventType || e.TenantID != tenantID || e.ProjectID != projectID ||
		!configIdentifier.MatchString(id) || !configIdentifier.MatchString(tenantID) || !configIdentifier.MatchString(projectID) ||
		e.OccurredAt.IsZero() || e.SchemaVersion != 1 || e.Data == nil || !configIdentifier.MatchString(e.Resource.ID) ||
		e.Resource.Type != resourceType(eventType) || (e.Resource.Type != "project_config" && e.Resource.Revision != 0) {
		return SubscriptionEvent{}, errors.New("invalid customer snapshot scope")
	}
	if allFieldsRequired(e.Type) && len(e.Data) != len(def.fields) {
		return SubscriptionEvent{}, errors.New("incomplete customer snapshot")
	}
	if key := projectConfigEventRevisionField(e.Type); key != "" {
		var revision int64
		if e.Resource.ID != e.ProjectID || json.Unmarshal(e.Data[key], &revision) != nil || revision != e.Resource.Revision {
			return SubscriptionEvent{}, errors.New("invalid customer configuration")
		}
	}
	for key, value := range e.Data {
		if !slices.Contains(def.fields, key) {
			return SubscriptionEvent{}, errors.New("unexpected customer field")
		}
		v, valid := projectSubscriptionEventField(subscriptionEventFieldKind(e.Type, key), value)
		if !valid {
			return SubscriptionEvent{}, errors.New("invalid customer field")
		}
		e.Data[key] = v
	}
	if e.Actor != nil && !validPublicActor(e) {
		return SubscriptionEvent{}, errors.New("invalid customer actor")
	}
	return e, nil
}

func validPublicActor(e SubscriptionEvent) bool {
	if IsRecordRecycleEvent(e.Type) {
		return false
	}
	a := e.Actor
	return (a.Kind == "member" && a.ApplicationID == "" && a.InstallationID == "") ||
		(a.Kind == "application" && configIdentifier.MatchString(a.ApplicationID) && configIdentifier.MatchString(a.InstallationID))
}

// ReadDelivery applies the live access returned alongside the unchanged
// snapshot. SQL filters invisible rows before expiry checks and pagination.
func ReadDelivery(raw []byte, tenantID, projectID, id, eventType string) (SubscriptionEvent, error) {
	var row struct {
		Access
		Snapshot json.RawMessage `json:"snapshot"`
	}
	if err := json.Unmarshal(raw, &row); err != nil {
		return SubscriptionEvent{}, errors.New("invalid event access")
	}
	e, err := ReadSnapshot(row.Snapshot, tenantID, projectID, id, eventType)
	if err != nil {
		return SubscriptionEvent{}, err
	}
	if !row.narrow(&e) {
		return SubscriptionEvent{}, errors.New("no permitted event changes")
	}
	return e, nil
}

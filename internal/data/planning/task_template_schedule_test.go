package planning

import (
	"errors"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
)

func TestTaskTemplateScheduleRulesUseWorkdaysInBothDirections(t *testing.T) {
	calendar := planningbiz.TenantWorkCalendar{WorkingWeekdays: []int{1, 2, 3, 4, 5}, Rules: []planningbiz.WorkCalendarRule{{Date: "2026-12-10", Working: false}}}
	zero, two := 0, 2
	template := configmodel.TaskTemplate{
		Items: []configmodel.TaskTemplateItem{
			{ID: "author", Title: "编写", DurationWorkdays: &two, EstimateMinutes: &zero},
			{ID: "ship", Title: "发布", DependsOn: []string{"author"}},
		},
		ScheduleRules: []configmodel.TaskTemplateScheduleRule{{
			Source:         configmodel.TaskTemplateScheduleEndpoint{TaskItemID: "author"},
			Target:         configmodel.TaskTemplateScheduleEndpoint{TaskItemID: "ship"},
			SourceDate:     "finish",
			TargetDate:     "start",
			OffsetWorkdays: 1,
		}},
	}
	for _, input := range []planningbiz.TaskTemplateScheduleInput{
		{AnchorDate: "2026-12-07", ScheduleDirection: "forward"},
		{AnchorDate: "2026-12-11", ScheduleDirection: "backward"},
	} {
		t.Run(input.ScheduleDirection, func(t *testing.T) {
			items, err := planTaskTemplateSchedule(t.Context(), calendar, template, input)
			if err != nil || len(items) != 2 {
				t.Fatalf("could not schedule task template: %+v, %v", items, err)
			}
			first, second := items[0].Schedule, items[1].Schedule
			if first.StartDate != "2026-12-07" || first.DueDate != "2026-12-08" || first.EstimateMinutes == nil || *first.EstimateMinutes != 0 ||
				second.StartDate != "2026-12-11" || second.DueDate != "2026-12-11" {
				t.Fatalf("relative rules did not preserve duration and skip the holiday: %+v", items)
			}
		})
	}
	template.ScheduleRules[0].Source = configmodel.TaskTemplateScheduleEndpoint{NodeID: "release"}
	_, err := planTaskTemplateSchedule(t.Context(), calendar, template, planningbiz.TaskTemplateScheduleInput{AnchorDate: "2026-12-07", ScheduleDirection: "forward"})
	var domain *errs.Error
	if !errors.As(err, &domain) || domain.Code != "task_template_schedule_parent_rule" {
		t.Fatalf("expected task_template_schedule_parent_rule, got %v", err)
	}
}

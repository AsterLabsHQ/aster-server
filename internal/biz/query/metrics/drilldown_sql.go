package metrics

import (
	"encoding/json"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func (item *PanoramaMetricDrilldownItem) SetContribution(projected *string, formula bool) error {
	tooLong := func() error {
		return errs.Invalid("panorama_metric_contribution_limit", "单条工作项的指标数值超过 4096 字节，请调整指标或缩小查询范围")
	}
	if projected == nil || *projected == "" {
		return tooLong()
	}
	if !formula {
		item.Contribution = *projected
		return nil
	}
	if err := json.Unmarshal([]byte(*projected), &item.Contributions); err != nil {
		return err
	}
	for _, contribution := range item.Contributions {
		if contribution == "" {
			return tooLong()
		}
	}
	return nil
}

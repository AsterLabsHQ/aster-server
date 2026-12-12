package archmap

import (
	"slices"
	"testing"
)

func TestRuntimeTransactionEffects(t *testing.T) {
	for source, want := range map[string][]string{
		`SELECT 'SET LOCAL jit=off', 'set_config(', $$SAVEPOINT a$$ /* set_config() */`:    nil,
		`SET /* scope */ LOCAL jit=off; SELECT pg_catalog."set_config"('jit', 'on', true)`: {"SET_LOCAL", "set_config"},
		`SELECT set_config('jit',$1,true), SET_CONFIG('work_mem',$2,true)`:                 {"set_config", "set_config"},
		`SAVEPOINT a; ROLLBACK TO SAVEPOINT a; RELEASE SAVEPOINT a`:                        {"SAVEPOINT", "ROLLBACK_TO", "RELEASE_SAVEPOINT"},
	} {
		effects, err := InspectRuntimeSQL(source, nil, nil)
		if err != nil || !slices.Equal(effects.Transaction, want) {
			t.Errorf("transaction effects of %q = %v, %v, want %v", source, effects.Transaction, err, want)
		}
	}
}

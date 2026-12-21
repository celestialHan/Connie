package store

import (
	"slices"

	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
)

type HostFacts struct{ DB *Store }

func (f HostFacts) Save(proof model.Evidence) error {
	if proof.Claim == "" || proof.Task == "" || proof.Turn == "" || !proof.Verified || !proof.Owned {
		return runtime.ErrBinding
	}
	return f.DB.Transaction(func(t *Tx) error {
		var old model.Evidence
		found, err := t.Get(Host, "native:"+proof.Claim, &old)
		if err != nil {
			return err
		}
		if found && (old.Turn != proof.Turn || old.State != proof.State || old.Summary != proof.Summary) {
			return runtime.ErrBinding
		}
		return t.Save(Host, "native:"+proof.Claim, proof)
	})
}

func (f HostFacts) Load(claim string) (proof model.Evidence, err error) {
	err = f.DB.Transaction(func(t *Tx) error {
		found, err := t.Get(Host, "native:"+claim, &proof)
		if err != nil {
			return err
		}
		if found {
			return nil
		}
		var legacy struct {
			model.Evidence
			Thread   string `json:"native_thread_id"`
			Instance string `json:"host_instance_id"`
			PID      int    `json:"host_pid"`
		}
		found, err = t.Get(Host, "task:"+claim, &legacy)
		if err != nil {
			return err
		}
		if !found || !legacy.Verified || legacy.Claim != claim || legacy.Thread == "" || legacy.Instance == "" || legacy.PID < 2 ||
			!slices.Contains([]string{"succeeded", "failed", "cancelled"}, legacy.State) {
			return runtime.ErrUnavailable
		}
		proof = legacy.Evidence
		proof.Owned, proof.Thread, proof.Source = true, legacy.Thread, "legacy_codex_fact"
		return nil
	})
	return
}

package runner

import (
	"fmt"

	"go.uber.org/zap"

	"github.com/Toshik1978/tgshd/pkg/health/notify"
	"github.com/Toshik1978/tgshd/pkg/health/recovery"
	"github.com/Toshik1978/tgshd/pkg/health/store"
)

const (
	// KeyRestore is the checker error of a persister that cannot restore.
	KeyRestore = "health/state/restore"
	// KVCheckerOpen is the kv key of the open checker errors.
	KVCheckerOpen = "health.checker.open"
	keyPersist    = "health/state/save"
)

// Persister keeps a check's own state (e.g. drive baselines, a log cursor) in
// the store. Restore receives the stored state once, after the first
// successful Load (an empty state when the runner has no store). Checks keep
// running from memory while Load fails, so they may run before Restore: a
// check whose judgement depends on its restored state must refuse to run
// until then (as the disks and kernel checks do). Save adds the check's state
// to every checkpoint, which only happens once loaded. A failure of either is
// a checker error; the others still run.
type Persister interface {
	Restore(st store.State) error
	Save(st *store.State) error
}

// KVState is check state kept as one kv value; the kernel and temperatures
// checks satisfy it.
type KVState interface {
	Export() (string, error)
	Restore(data string) error
}

// KVPersister persists a KVState under Key in the store's kv.
type KVPersister struct {
	Key   string
	State KVState
}

// Restore implements Persister: it hands over the stored value, empty when
// there is none.
func (p KVPersister) Restore(st store.State) error {
	if err := p.State.Restore(st.KV[p.Key]); err != nil {
		return fmt.Errorf("restore %s: %w", p.Key, err)
	}

	return nil
}

// Save implements Persister. A failed export leaves the kv untouched.
func (p KVPersister) Save(st *store.State) error {
	data, err := p.State.Export()
	if err != nil {
		return fmt.Errorf("save %s: %w", p.Key, err)
	}
	if st.KV == nil {
		st.KV = map[string]string{}
	}
	st.KV[p.Key] = data

	return nil
}

// kvFuncs is a KVState made of an export and a restore function.
type kvFuncs struct {
	export  func() (string, error)
	restore func(data string) error
}

// Export implements KVState.
func (f kvFuncs) Export() (string, error) { return f.export() }

// Restore implements KVState.
func (f kvFuncs) Restore(data string) error { return f.restore(data) }

// deliveryPersisters keep the notifier's delivery state in kv, so a restart
// neither emails the Telegram failure twice (FR-029), nor sends a PROBLEM by
// SMS again or loses the SMS of its RESOLVED (FR-030), nor loses a listed
// PROBLEM or the Folded count (FR-031).
func deliveryPersisters(n *notify.Notifier) []Persister {
	return []Persister{
		KVPersister{Key: notify.KVChannels, State: kvFuncs{export: n.ExportChannels, restore: n.RestoreChannels}},
		KVPersister{
			Key:   notify.KVSMSProblems,
			State: kvFuncs{export: n.ExportSMSProblems, restore: n.RestoreSMSProblems},
		},
		KVPersister{
			Key:   notify.KVUndelivered,
			State: kvFuncs{export: n.ExportUndelivered, restore: n.RestoreUndelivered},
		},
	}
}

// ownPersisters keep the runner's own state in kv: the notifier's delivery
// state, then the maintenance-lock observation, so the stuck limit (FR-027)
// keeps its clock across a restart.
func ownPersisters(r *Runner) []Persister {
	return append(deliveryPersisters(r.notifier),
		KVPersister{
			Key:   KVMaintenance,
			State: kvFuncs{export: r.exportMaintenance, restore: r.restoreMaintenance},
		},
		KVPersister{
			Key:   KVCheckerOpen,
			State: kvFuncs{export: r.exportCheckerOpen, restore: r.restoreCheckerOpen},
		})
}

// exportCheckerOpen encodes the open checker errors for kv.
func (r *Runner) exportCheckerOpen() (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	data, err := r.open.Encode()
	if err != nil {
		return "", fmt.Errorf("encode open checker errors: %w", err)
	}

	return data, nil
}

// restoreCheckerOpen merges the stored open checker errors into memory, then
// drops those of a check no longer configured or open longer than
// recovery.MaxAge, logging each dropped key.
func (r *Runner) restoreCheckerOpen(data string) error {
	stored, err := recovery.Decode(data)
	if err != nil {
		return fmt.Errorf("decode open checker errors: %w", err)
	}

	configured := make(map[string]bool, len(r.opts.Checks))
	for i := range r.opts.Checks {
		configured[r.opts.Checks[i].Name] = true
	}

	r.mu.Lock()
	r.open.Restore(stored)
	dropped := r.open.Prune(func(owner string) bool { return configured[owner] }, r.opts.Now(), recovery.MaxAge)
	r.mu.Unlock()

	for _, key := range dropped {
		r.opts.Logger.Info("dropped a stale open checker error", zap.String("key", key))
	}

	return nil
}

// restore hands the loaded state to every persister in ps and keeps the
// failures for raiseLoadFailure. The caller holds r.loadMu.
func (r *Runner) restore(ps []Persister, st store.State) {
	for _, p := range ps {
		if err := p.Restore(st); err != nil {
			r.restoreErrs = append(r.restoreErrs, err)
		}
	}
}

// persist adds the runner's own state and every persister's state to a
// checkpoint, raising failures. When every persister saved, the open save error
// recovers (a recovery is delivered at once, the open set is stored by the next
// checkpoint).
func (r *Runner) persist(st *store.State) {
	ownOK := r.save(r.own, st)
	if r.save(r.opts.Persisters, st) && ownOK {
		r.recoverStep(keyPersist)
	}
}

// save adds the state of every persister in ps to a checkpoint, raising
// failures (the key is rate-limited, so only the first of several is sent). It
// reports whether every persister saved.
func (r *Runner) save(ps []Persister, st *store.State) bool {
	ok := true
	for _, p := range ps {
		if err := p.Save(st); err != nil {
			ok = false
			r.reportStep(keyPersist, "cannot save state: "+err.Error())
		}
	}

	return ok
}

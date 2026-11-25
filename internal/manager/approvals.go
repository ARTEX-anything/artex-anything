// approvals.go: the cross-task approvals surface for the server. Approvals
// live in each pack's store (loop.StoreApprovalSink writes them there), so
// "pending everywhere" means: every pack store × every task in it.
// DecideApproval resolves the owning store by first checking each store's
// PENDING set — approval ids are per-pack autoincrements, so deciding "the
// id 7 that is pending in pack X" can never hit a same-numbered row in
// another pack.
package manager

import (
	"context"
	"fmt"

	"github.com/artex-anything/artex-anything/engine/store"
)

// PendingApprovals lists every undecided approval across all pack stores,
// oldest first.
func (m *Manager) PendingApprovals() ([]store.Approval, error) {
	ctx := context.Background()
	var out []store.Approval
	m.mu.Lock()
	names := make([]string, 0, len(m.stores))
	for name := range m.stores {
		names = append(names, name)
	}
	m.mu.Unlock()

	for _, name := range names {
		st, err := m.Store(name)
		if err != nil {
			return nil, err
		}
		tasks, err := st.ListTasks(ctx, "", 0)
		if err != nil {
			return nil, fmt.Errorf("manager: approvals: listing tasks for pack %s: %w", name, err)
		}
		for _, t := range tasks {
			pending, err := st.PendingApprovals(ctx, t.ID)
			if err != nil {
				return nil, fmt.Errorf("manager: approvals: pack %s task %d: %w", name, t.ID, err)
			}
			out = append(out, pending...)
		}
	}
	// Oldest first across packs.
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].ID < out[j-1].ID; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out, nil
}

// DecideApproval resolves the pack store that currently has the approval
// pending and CASes it pending → approved|denied. Unknown or already-decided
// ids error.
func (m *Manager) DecideApproval(id int64, approve bool, reason string) error {
	ctx := context.Background()
	m.mu.Lock()
	names := make([]string, 0, len(m.stores))
	for name := range m.stores {
		names = append(names, name)
	}
	m.mu.Unlock()

	var owner store.GraphStore
	for _, name := range names {
		st, err := m.Store(name)
		if err != nil {
			return err
		}
		tasks, err := st.ListTasks(ctx, "", 0)
		if err != nil {
			return err
		}
		for _, t := range tasks {
			pending, err := st.PendingApprovals(ctx, t.ID)
			if err != nil {
				return err
			}
			for _, a := range pending {
				if a.ID == id {
					owner = st
					break
				}
			}
			if owner != nil {
				break
			}
		}
		if owner != nil {
			break
		}
	}
	if owner == nil {
		return fmt.Errorf("manager: approval %d not found (unknown or already decided)", id)
	}
	if err := owner.DecideApproval(ctx, id, approve, reason); err != nil {
		return err
	}
	m.logf("approval %d decided: approved=%t (%s)", id, approve, reason)
	return nil
}

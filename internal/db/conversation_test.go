package db

import (
	"fmt"
	"sort"
	"sync"
	"testing"
	"time"
)

func strp(s string) *string { return &s }
func boolp(b bool) *bool    { return &b }

func TestConversationCRUDRoundTrip(t *testing.T) {
	d := openTestDB(t)

	c, err := d.CreateConversation("pentest", "first chat")
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if c.ID <= 0 {
		t.Fatalf("CreateConversation id = %d, want > 0", c.ID)
	}
	if c.AgentKey != "pentest" || c.Title != "first chat" {
		t.Errorf("returned row = %+v, want agent_key=pentest title='first chat'", c)
	}
	if c.Pinned || c.PinnedAt != nil {
		t.Errorf("fresh conversation pinned = %v/%v, want unpinned", c.Pinned, c.PinnedAt)
	}

	got, err := d.GetConversation(c.ID)
	if err != nil {
		t.Fatalf("GetConversation: %v", err)
	}
	if got == nil {
		t.Fatal("GetConversation: nil, want row")
	}
	if got.ID != c.ID || got.Title != "first chat" || got.CreatedAt.IsZero() || got.UpdatedAt.IsZero() {
		t.Errorf("round trip mismatch: created=%+v got=%+v", c, got)
	}

	missing, err := d.GetConversation(424242)
	if err != nil {
		t.Fatalf("GetConversation(missing): %v", err)
	}
	if missing != nil {
		t.Errorf("GetConversation(missing) = %+v, want nil", missing)
	}

	if err := d.DeleteConversation(c.ID); err != nil {
		t.Fatalf("DeleteConversation: %v", err)
	}
	if got, _ := d.GetConversation(c.ID); got != nil {
		t.Errorf("conversation still present after delete")
	}
}

func TestListConversationsPinnedFirstThenUpdatedDesc(t *testing.T) {
	d := openTestDB(t)

	ids := make([]int64, 4)
	for i, title := range []string{"oldest", "older", "newer", "newest"} {
		c, err := d.CreateConversation("agent", title)
		if err != nil {
			t.Fatalf("CreateConversation(%s): %v", title, err)
		}
		ids[i] = c.ID
		// Stagger updated_at deterministically (ids alone would also order,
		// but the test must pin the updated_at column's role).
		ts := time.Now().UTC().Add(time.Duration(i) * time.Minute).Format(sqliteTimeLayout)
		if _, err := d.db.Exec(`UPDATE conversations SET updated_at=? WHERE id=?`, ts, c.ID); err != nil {
			t.Fatalf("stagger updated_at: %v", err)
		}
	}

	// Pin the OLDEST thread: it must jump to the front.
	pin := true
	if _, err := d.UpdateConversation(ids[0], ConversationPatch{Pinned: &pin}); err != nil {
		t.Fatalf("pin: %v", err)
	}

	got, err := d.ListConversations()
	if err != nil {
		t.Fatalf("ListConversations: %v", err)
	}
	if len(got) != 4 {
		t.Fatalf("ListConversations len = %d, want 4", len(got))
	}
	wantOrder := []string{"oldest", "newest", "newer", "older"}
	for i, w := range wantOrder {
		if got[i].Title != w {
			t.Errorf("position %d = %q, want %q", i, got[i].Title, w)
		}
	}
	if !got[0].Pinned || got[0].PinnedAt == nil {
		t.Errorf("front row not flagged pinned: %+v", got[0])
	}
}

func TestUpdateConversationPatch(t *testing.T) {
	d := openTestDB(t)

	c, err := d.CreateConversation("agent", "t0")
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}

	// Title-only patch must not touch pin state.
	if _, err := d.UpdateConversation(c.ID, ConversationPatch{Title: strp("t1")}); err != nil {
		t.Fatalf("patch title: %v", err)
	}
	got, _ := d.GetConversation(c.ID)
	if got.Title != "t1" || got.Pinned || got.PinnedAt != nil {
		t.Errorf("after title patch: %+v", got)
	}

	// Pin: sets pinned_at.
	if _, err := d.UpdateConversation(c.ID, ConversationPatch{Pinned: boolp(true)}); err != nil {
		t.Fatalf("pin: %v", err)
	}
	got, _ = d.GetConversation(c.ID)
	if !got.Pinned || got.PinnedAt == nil {
		t.Fatalf("after pin: pinned=%v pinned_at=%v, want pinned with timestamp", got.Pinned, got.PinnedAt)
	}
	pinnedAt := *got.PinnedAt

	// Re-pin (no-op patch): pin order preserved — pinned_at unchanged.
	if _, err := d.UpdateConversation(c.ID, ConversationPatch{Pinned: boolp(true)}); err != nil {
		t.Fatalf("re-pin: %v", err)
	}
	got, _ = d.GetConversation(c.ID)
	if got.PinnedAt == nil || !got.PinnedAt.Equal(pinnedAt) {
		t.Errorf("re-pin changed pinned_at: %v -> %v, want preserved", pinnedAt, got.PinnedAt)
	}

	// Combined patch: title + unpin clears pinned_at.
	if _, err := d.UpdateConversation(c.ID, ConversationPatch{Title: strp("t2"), Pinned: boolp(false)}); err != nil {
		t.Fatalf("unpin: %v", err)
	}
	got, _ = d.GetConversation(c.ID)
	if got.Title != "t2" || got.Pinned || got.PinnedAt != nil {
		t.Errorf("after unpin patch: %+v", got)
	}

	// Empty patch is a no-op that still returns the row.
	if _, err := d.UpdateConversation(c.ID, ConversationPatch{}); err != nil {
		t.Fatalf("empty patch: %v", err)
	}
	got, _ = d.GetConversation(c.ID)
	if got.Title != "t2" || got.Pinned {
		t.Errorf("empty patch mutated row: %+v", got)
	}

	// Unknown id -> nil, nil.
	upd, err := d.UpdateConversation(424242, ConversationPatch{Title: strp("x")})
	if err != nil {
		t.Fatalf("UpdateConversation(missing): %v", err)
	}
	if upd != nil {
		t.Errorf("UpdateConversation(missing) = %+v, want nil", upd)
	}
}

func TestTouchConversationBumpsUpdatedAt(t *testing.T) {
	d := openTestDB(t)

	c, err := d.CreateConversation("agent", "touch me")
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}

	// Rewind the updated_at column first, then read it back, so the bump is
	// observable despite millisecond clock resolution.
	ts := time.Now().UTC().Add(-time.Hour).Format(sqliteTimeLayout)
	if _, err := d.db.Exec(`UPDATE conversations SET updated_at=? WHERE id=?`, ts, c.ID); err != nil {
		t.Fatalf("rewind updated_at: %v", err)
	}
	before, _ := d.GetConversation(c.ID)

	if err := d.TouchConversation(c.ID); err != nil {
		t.Fatalf("TouchConversation: %v", err)
	}
	after, _ := d.GetConversation(c.ID)
	if !after.UpdatedAt.After(before.UpdatedAt) {
		t.Errorf("TouchConversation did not bump updated_at: before=%v after=%v", before.UpdatedAt, after.UpdatedAt)
	}
}

func TestAppendConvActivityIncreasingIDs(t *testing.T) {
	d := openTestDB(t)
	c, err := d.CreateConversation("agent", "activity")
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}

	prev := int64(0)
	for i := 0; i < 5; i++ {
		id, err := d.AppendConvActivity(c.ID, ConvActivity{
			Worker:  "assistant",
			Kind:    "message",
			Summary: fmt.Sprintf("step %d", i),
			Detail:  fmt.Sprintf("detail %d", i),
		})
		if err != nil {
			t.Fatalf("AppendConvActivity(%d): %v", i, err)
		}
		if id <= prev {
			t.Fatalf("AppendConvActivity id = %d, want > %d", id, prev)
		}
		prev = id
	}

	acts, cursor, err := d.ConvActivityList(c.ID, 0, 0)
	if err != nil {
		t.Fatalf("ConvActivityList: %v", err)
	}
	if len(acts) != 5 || cursor != prev {
		t.Fatalf("list len=%d cursor=%d, want 5/%d", len(acts), cursor, prev)
	}
	for i := 1; i < len(acts); i++ {
		if acts[i].ID <= acts[i-1].ID {
			t.Errorf("list not ascending: %d after %d", acts[i].ID, acts[i-1].ID)
		}
	}
	if acts[0].Summary != "step 0" || acts[0].Kind != "message" || acts[0].Worker != "assistant" {
		t.Errorf("round-trip fields mismatch: %+v", acts[0])
	}
	if acts[0].Detail != "" {
		t.Errorf("list payload must be summary-only, got detail %q", acts[0].Detail)
	}

	// Lazy detail load.
	detail, err := d.ConvActivityDetail(c.ID, acts[0].ID)
	if err != nil {
		t.Fatalf("ConvActivityDetail: %v", err)
	}
	if detail != "detail 0" {
		t.Errorf("ConvActivityDetail = %q, want %q", detail, "detail 0")
	}
	if missing, err := d.ConvActivityDetail(c.ID, 424242); err != nil || missing != "" {
		t.Errorf("ConvActivityDetail(missing) = (%q,%v), want empty,nil", missing, err)
	}
}

func TestConvActivityListSinceCursor(t *testing.T) {
	d := openTestDB(t)
	c, _ := mustConvWithActs(t, d, 6)

	// Only rows after the cursor (exclusive), ascending, capped by limit.
	acts, cursor, err := d.ConvActivityList(c.ID, 2, 0)
	if err != nil {
		t.Fatalf("ConvActivityList: %v", err)
	}
	if len(acts) != 4 || acts[0].ID != 3 {
		t.Fatalf("since=2: len=%d first=%d, want 4 rows starting at id 3", len(acts), acts[0].ID)
	}
	if cursor != acts[len(acts)-1].ID {
		t.Errorf("cursor = %d, want %d", cursor, acts[len(acts)-1].ID)
	}

	// limit caps the window; cursor advances only over returned rows.
	acts, cursor, err = d.ConvActivityList(c.ID, 0, 2)
	if err != nil {
		t.Fatalf("ConvActivityList(limit): %v", err)
	}
	if len(acts) != 2 || cursor != acts[1].ID {
		t.Fatalf("limit=2: len=%d cursor=%d, want 2 rows, cursor = last id", len(acts), cursor)
	}
	// Polling from that cursor resumes after it (ids 3..6 for a 6-row conv).
	resumed, rc, err := d.ConvActivityList(c.ID, cursor, 0)
	if err != nil || len(resumed) != 4 || resumed[0].ID != cursor+1 {
		t.Errorf("poll from cursor %d: (%d rows, cursor %d, err %v), want 4 rows starting at id %d",
			cursor, len(resumed), rc, err, cursor+1)
	}
	// Cursor at the head: poll returns nothing, cursor unchanged.
	head, _, err := d.ConvActivityList(c.ID, 0, 0)
	if err != nil {
		t.Fatalf("full list: %v", err)
	}
	more, c2, err := d.ConvActivityList(c.ID, head[len(head)-1].ID, 0)
	if err != nil || len(more) != 0 || c2 != head[len(head)-1].ID {
		t.Errorf("poll at head: (%d rows, cursor %d, err %v), want 0 rows, cursor %d, nil",
			len(more), c2, err, head[len(head)-1].ID)
	}
}

func TestConvActivityPageBackward(t *testing.T) {
	d := openTestDB(t)
	c, _ := mustConvWithActs(t, d, 10)

	// Latest page: before<=0, limit 4 → ids 7..10 ascending, hasMore=true.
	acts, hasMore, err := d.ConvActivityPage(c.ID, 0, 4)
	if err != nil {
		t.Fatalf("ConvActivityPage: %v", err)
	}
	if len(acts) != 4 || acts[0].ID != 7 || acts[3].ID != 10 {
		t.Fatalf("latest page = ids %v, want 7..10", idsOf(acts))
	}
	if !hasMore {
		t.Error("latest page: hasMore = false, want true (older rows exist)")
	}

	// Next older window before id 7 → 3..6, ascending, hasMore=true.
	acts, hasMore, err = d.ConvActivityPage(c.ID, acts[0].ID, 4)
	if err != nil {
		t.Fatalf("ConvActivityPage(before): %v", err)
	}
	if len(acts) != 4 || acts[0].ID != 3 || acts[3].ID != 6 || !hasMore {
		t.Fatalf("second page ids=%v hasMore=%v, want 3..6 true", idsOf(acts), hasMore)
	}

	// Oldest window before 3 → 1..2, ascending, hasMore=false.
	acts, hasMore, err = d.ConvActivityPage(c.ID, acts[0].ID, 4)
	if err != nil {
		t.Fatalf("ConvActivityPage(oldest): %v", err)
	}
	if len(acts) != 2 || acts[0].ID != 1 || acts[1].ID != 2 || hasMore {
		t.Fatalf("oldest page ids=%v hasMore=%v, want 1..2 false", idsOf(acts), hasMore)
	}

	// before past the beginning (below the lowest id) → empty page, no more.
	// (before above the max id is simply the latest page.)
	acts, hasMore, err = d.ConvActivityPage(c.ID, 1, 4)
	if err != nil || len(acts) != 0 || hasMore {
		t.Errorf("before below lowest id: (%v, %v, %v), want empty,false,nil", idsOf(acts), hasMore, err)
	}
	// before above the max id = the latest page.
	acts, hasMore, err = d.ConvActivityPage(c.ID, 999999, 4)
	if err != nil || len(acts) != 4 || acts[0].ID != 7 || !hasMore {
		t.Errorf("before above max id: (%v, %v, %v), want ids 7..10, hasMore=true, nil", idsOf(acts), hasMore, err)
	}
}

func TestDeleteConversationCascadesActivities(t *testing.T) {
	d := openTestDB(t)
	c, last := mustConvWithActs(t, d, 3)

	if err := d.DeleteConversation(c.ID); err != nil {
		t.Fatalf("DeleteConversation: %v", err)
	}
	if _, _, err := d.ConvActivityList(c.ID, 0, 0); err != nil {
		t.Fatalf("ConvActivityList after cascade delete: %v", err)
	}
	var n int
	if err := d.db.QueryRow(`SELECT count(*) FROM conversation_activities WHERE conversation_id=?`, c.ID).Scan(&n); err != nil {
		t.Fatalf("count after delete: %v", err)
	}
	if n != 0 {
		t.Errorf("activities survived delete: count=%d", n)
	}
	// Detail lookup for an orphaned row id returns ''.
	if s, err := d.ConvActivityDetail(c.ID, last); err != nil || s != "" {
		t.Errorf("ConvActivityDetail after delete = (%q,%v), want empty,nil", s, err)
	}
}

func TestValidAgentKey(t *testing.T) {
	// Exactly the three builtin identities are valid (ARTEX parity: users
	// open standalone chats with the planner / main / worker agents).
	for _, key := range AgentKeys {
		if !ValidAgentKey(key) {
			t.Errorf("ValidAgentKey(%q) = false, want true", key)
		}
	}
	for _, key := range []string{"", "   ", "pentest", "auto", "my-agent", "planner2", "mainagentx", "Planner"} {
		if ValidAgentKey(key) {
			t.Errorf("ValidAgentKey(%q) = true, want false", key)
		}
	}
}

func TestConcurrentAppendConvActivityRaceSafe(t *testing.T) {
	d := openTestDB(t)
	c, err := d.CreateConversation("agent", "race")
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}

	const goroutines = 8
	const per = 10
	var mu sync.Mutex
	got := make(map[int64]bool, goroutines*per)
	var wg sync.WaitGroup
	errs := make(chan error, goroutines*per)
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(k int) {
			defer wg.Done()
			for i := 0; i < per; i++ {
				id, err := d.AppendConvActivity(c.ID, ConvActivity{
					Kind:    "message",
					Worker:  "worker-1",
					Summary: fmt.Sprintf("g%d step %d", k, i),
				})
				if err != nil {
					errs <- err
					continue
				}
				mu.Lock()
				got[id] = true
				mu.Unlock()
			}
		}(g)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent AppendConvActivity: %v", err)
	}

	acts, cursor, err := d.ConvActivityList(c.ID, 0, 0)
	if err != nil {
		t.Fatalf("ConvActivityList: %v", err)
	}
	if len(acts) != goroutines*per {
		t.Fatalf("stored %d activities, want %d", len(acts), goroutines*per)
	}
	if cursor != acts[len(acts)-1].ID {
		t.Errorf("cursor %d != max id %d", cursor, acts[len(acts)-1].ID)
	}
	if len(got) != goroutines*per {
		t.Errorf("append returned %d distinct ids, want %d (duplicates?)", len(got), goroutines*per)
	}
	ids := make([]int64, 0, len(acts))
	for _, a := range acts {
		ids = append(ids, a.ID)
	}
	if !sort.SliceIsSorted(ids, func(i, j int) bool { return ids[i] < ids[j] }) {
		t.Errorf("ids not ascending after concurrent appends: %v", ids)
	}
}

// mustConvWithActs creates one conversation and appends n activities, then
// compacts the rowid sequence to 1..n so cursor tests can pin exact ids.
func mustConvWithActs(t *testing.T, d *DB, n int) (*Conversation, int64) {
	t.Helper()
	c, err := d.CreateConversation("agent", "acts")
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	var last int64
	for i := 0; i < n; i++ {
		id, err := d.AppendConvActivity(c.ID, ConvActivity{
			Worker:  "assistant",
			Kind:    "message",
			Summary: fmt.Sprintf("step %d", i+1),
			Detail:  fmt.Sprintf("detail %d", i+1),
		})
		if err != nil {
			t.Fatalf("AppendConvActivity: %v", err)
		}
		last = id
	}
	// Fresh DB => ids are 1..n already, but assert rather than assume.
	if last != int64(n) {
		t.Fatalf("activity ids are not 1..%d (last=%d); cursor tests assume a fresh sequence", n, last)
	}
	return c, last
}

func idsOf(acts []ConvActivity) []int64 {
	out := make([]int64, len(acts))
	for i, a := range acts {
		out[i] = a.ID
	}
	return out
}

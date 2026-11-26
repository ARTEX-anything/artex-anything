package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// wizardAnswersYAML is a compact valid survey (mirrors the exemplars).
const wizardAnswersYAML = `apiVersion: artex-anything.dev/survey/v1alpha1
domain:
  name: wizard-test-pack
  description: >
    Autonomous test domain: the engine explores a target, records items as
    ground truth, and verifies the goal with the repo check suite.
  keywords: [test, wizard]
  language: en
entities:
  - name: item
    label: Item
    description: One discovered item, identified by its name.
    dedupKey: [name]
    softIdentity: false
goal:
  autoProve: true
  proverKind: command
  command: [go, test, ./...]
  passWhen: exitZero
guard:
  denyPatterns:
    - "rm -rf /"
tuning:
  workers: 1
`

// waitForJob polls a job to a terminal status and returns the final body.
func waitForJob(t *testing.T, f *serverFixture, id string, d time.Duration) map[string]any {
	t.Helper()
	deadline := time.Now().Add(d)
	var out map[string]any
	for time.Now().Before(deadline) {
		res := f.do("GET", "/api/jobs/"+id, "")
		if res.Code != http.StatusOK {
			t.Fatalf("job get: %d %s", res.Code, res.Body.String())
		}
		decodeInto(t, res, &out)
		if s, _ := out["status"].(string); s == jobDone || s == jobFailed {
			return out
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("job %s never settled; last body: %v", id, out)
	return nil
}

// The wizard job: answers YAML → Generate → ValidatePack, pack lands under
// PacksDir.
func TestJobWizardHappyPath(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})

	res := f.do("POST", "/api/jobs", fmt.Sprintf(`{"kind":"wizard","params":{"answers":%s}}`,
		mustJSONString(t, wizardAnswersYAML)))
	if res.Code != http.StatusAccepted {
		t.Fatalf("job create: %d %s", res.Code, res.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	decodeInto(t, res, &created)

	out := waitForJob(t, f, created.ID, 30*time.Second)
	if s, _ := out["status"].(string); s != "done" {
		t.Fatalf("wizard job: status=%s error=%v log=%v", out["status"], out["error"], out["log"])
	}
	packDir := filepath.Join(f.packsDir, "wizard-test-pack")
	if _, err := os.Stat(filepath.Join(packDir, "pack.yaml")); err != nil {
		t.Errorf("generated pack.yaml missing: %v", err)
	}

	// The generated pack shows up on the packs page and passes validation.
	res = f.do("GET", "/api/packs?validate=1", "")
	var packs struct {
		Packs []packDTO `json:"packs"`
	}
	decodeInto(t, res, &packs)
	var found *packDTO
	for i := range packs.Packs {
		if packs.Packs[i].Dir == "wizard-test-pack" {
			found = &packs.Packs[i]
		}
	}
	if found == nil {
		t.Fatalf("generated pack not listed: %+v", packs.Packs)
	}
	if found.Valid == nil || !*found.Valid {
		t.Errorf("generated pack validation: %+v", found)
	}
	if found.Name != "wizard-test-pack" || found.Version == "" {
		t.Errorf("pack identity: %+v", found)
	}
}

// The verify job (L0+L1) over a generated pack passes without a provider
// round-trip beyond registry construction.
func TestJobVerify(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})

	// Generate the pack first.
	res := f.do("POST", "/api/jobs", fmt.Sprintf(`{"kind":"wizard","params":{"answers":%s}}`,
		mustJSONString(t, wizardAnswersYAML)))
	var created struct {
		ID string `json:"id"`
	}
	decodeInto(t, res, &created)
	out := waitForJob(t, f, created.ID, 30*time.Second)
	if s, _ := out["status"].(string); s != "done" {
		t.Fatalf("wizard job failed: %v", out["error"])
	}

	res = f.do("POST", "/api/jobs", `{"kind":"verify","params":{"pack":"wizard-test-pack","level":1}}`)
	if res.Code != http.StatusAccepted {
		t.Fatalf("verify job create: %d %s", res.Code, res.Body.String())
	}
	decodeInto(t, res, &created)
	out = waitForJob(t, f, created.ID, 60*time.Second)
	if s, _ := out["status"].(string); s != "done" {
		t.Fatalf("verify job: %v", out["error"])
	}
	if pass, _ := out["result"].(map[string]any)["pass"].(bool); !pass {
		t.Errorf("verify L0/L1 did not pass: %+v", out["result"])
	}

	// An unknown pack fails the job with problems, not a panic.
	res = f.do("POST", "/api/jobs", `{"kind":"verify","params":{"pack":"does-not-exist","level":0}}`)
	decodeInto(t, res, &created)
	out = waitForJob(t, f, created.ID, 30*time.Second)
	// A gate failure is a DONE job whose report says fail — the job ran
	// fine; the pack under test is what failed.
	if s, _ := out["status"].(string); s != "done" {
		t.Fatalf("verify of unknown pack: status=%s, want done", out["status"])
	}
	resOut := out["result"].(map[string]any)
	if pass, _ := resOut["pass"].(bool); pass {
		t.Errorf("verify of unknown pack passed: %v", resOut)
	}
}

// Unknown job kinds are a 400; unknown job ids a 404.
func TestJobValidation(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})
	res := f.do("POST", "/api/jobs", `{"kind":"deploy","params":{}}`)
	if res.Code != http.StatusBadRequest {
		t.Errorf("unknown kind: %d, want 400", res.Code)
	}
	res = f.do("GET", "/api/jobs/nope", "")
	if res.Code != http.StatusNotFound {
		t.Errorf("unknown job: %d, want 404", res.Code)
	}
}

// Packs page: the fixture pack lists with its manifest identity; ?validate=1
// fills validation.
func TestPacksListing(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})
	res := f.do("GET", "/api/packs", "")
	var packs struct {
		Packs []packDTO `json:"packs"`
	}
	decodeInto(t, res, &packs)
	if len(packs.Packs) != 1 || packs.Packs[0].Dir != "dev" || packs.Packs[0].Name != "dev" {
		t.Fatalf("packs = %+v", packs.Packs)
	}
	if packs.Packs[0].Valid != nil {
		t.Errorf("validation ran without ?validate=1: %+v", packs.Packs[0])
	}

	res = f.do("GET", "/api/packs?validate=1", "")
	decodeInto(t, res, &packs)
	if packs.Packs[0].Valid == nil || !*packs.Packs[0].Valid {
		t.Errorf("fixture pack should validate: %+v", packs.Packs[0])
	}
	if !strings.Contains(packs.Packs[0].Description, "server test pack") {
		t.Errorf("description missing: %+v", packs.Packs[0])
	}
}

// mustJSONString encodes a Go string as a JSON string literal.
func mustJSONString(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

<!-- What our reviewers look for (see CONTRIBUTING.md):
     - Regression test that fails without the fix
     - Honest gate output (build/vet/gofmt/tests, exit code stated directly)
     - Claims pinned: if this touches a positioning claim
       (docs/positioning.md), name the test that pins the new behavior -->

## What & why

## Tests

- [ ] Regression test added (fails without the change)
- [ ] `CGO_ENABLED=0 go test -count=1 ./...` exit code stated: ___
- [ ] gofmt/vet/staticcheck clean
- [ ] webui touched: biome + tsc + CJK-lint clean

## Claims impact

<!-- Does this change, strengthen, or weaken a claim in docs/positioning.md?
     If it weakens one, say so — honesty is the positioning. -->

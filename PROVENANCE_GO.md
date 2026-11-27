# Go code provenance

This file tracks Go source in this repository that was copied or structurally
adapted from ARTEX (https://github.com/AnythingLight/ARTEX, AGPL-3.0), per the
project's license obligations. Each entry lists the source location, the
destination file, and what was adapted. Files not listed here contain no
ARTEX-derived Go code. Ports carry the same provenance note in a header
comment next to the ported code.

| Source (ARTEX) | Destination | Adaptations |
| --- | --- | --- |
| `server/manager.go:263-337` (settings keys, `Workers`/`SetWorkers` semantics, AGPL-3.0) | `internal/db/db.go` (`SettingWorkers`, `DefaultWorkers`, `DB.Workers`, `DB.SetWorkers`) | Postgres (`pg.GetSetting`/`pg.SetSetting`) → local sqlite `settings` table; no `Manager`; context-free method signatures; English error text. Open/migration/DSN/busy-retry plumbing is copied from this repo's own `engine/store/sqlite/store.go`, not ARTEX. |

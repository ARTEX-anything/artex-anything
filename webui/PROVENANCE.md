# webui provenance manifest

Every file in `webui/` that was **copied from ARTEX's frontend** must be listed in this manifest.
`webui/` is adapted from the web UI of [Autumn-27/ARTEX](https://github.com/Autumn-27/ARTEX)
(pentest UI), which is itself licensed **AGPL-3.0**. This repository is also AGPL-3.0, so the
copy-and-adapt is license-compliant; this manifest exists to make the provenance explicit and
auditable, per good AGPL practice and to keep ARTEX's attribution intact.

Rules for Stage C agents (and anyone adapting `webui/` further):

- One row per copied file (or per copied directory whose files are unmodified — then note that).
- `Source path` is the path inside ARTEX's `web/` directory at the commit you copied from
  (record the ARTEX commit hash once, in the row or in a footer line, when you start).
- `Adaptation notes` must say what changed — files listed with "verbatim" count as copies;
  genuinely new files (written for this project, not derived from ARTEX) do **not** go here.
- Engine-side code (`engine/`, `pack/`, `wizard/`) is *not* listed here: it is clean-room, see
  the README License section.

Source: <https://github.com/Autumn-27/ARTEX> — `web/` directory, license: AGPL-3.0.
ARTEX commit copied at: _fill in when the first files land_.

| Source path (ARTEX `web/`) | Local path (`webui/`) | Adaptation notes |
|---|---|---|
| _(empty — to be filled as Stage C lands)_ | | |

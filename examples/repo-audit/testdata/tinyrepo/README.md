# tinyaudit

A tiny metrics client. This README is part of the fixture: some of what it
claims is deliberately inaccurate, so the documentation-accuracy audit
dimension has real findings.

## Configuration

Set the `APP_CONFIG` environment variable to point the app at your
configuration file. Configuration is reloaded on every `RunApp` call.

> KNOWN ISSUE (documentation-accuracy): the code ignores `APP_CONFIG`
> entirely — `LoadConfig` always reads the hardcoded path
> `/etc/tinyaudit/config.yaml`.

## Error handling

`Divide` returns `ErrDivideByZero` when the divisor is zero, so callers can
handle division errors without recovering from panics.

> KNOWN ISSUE (documentation-accuracy): `ErrDivideByZero` does not exist;
> `Divide` panics on a zero divisor.

## Testing

The package is fully covered by its test suite.

> KNOWN ISSUE (documentation-accuracy): exactly one test exists (`TestAdd`);
> `Divide`, `LoadConfig`, `Fetch`, `RenderBadge`, and `RunApp` are untested.

## Dependencies

Dependencies are managed with Go modules and kept current.

> KNOWN ISSUE (dependency-hygiene): `go.mod` pins `github.com/google/uuid`
> at a 2016 pseudo-version and `golang.org/x/text` at v0.3.0 (years of
> security fixes behind); no `go.sum` is shipped, so builds cannot verify
> dependency integrity.

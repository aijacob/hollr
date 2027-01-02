# Contributing to Hollr

Thanks for helping. Bug reports, translations, docs and code are all welcome.

## Running locally

You need Go 1.26 or newer. There is no frontend build step: the agent app, widget and portal are plain ES modules in `web/`.

```sh
go run ./cmd/hollr -data ./dev-data
```

Open the address it prints and create an admin account. Edit files in `web/` and reload the page.

To test against Postgres:

```sh
HOLLR_DATABASE_URL=postgres://user:pass@localhost/hollr go run ./cmd/hollr
```

## Before you open a pull request

```sh
gofmt -l .        # should print nothing
go vet ./...
go test -race ./...
```

- Keep pull requests focused on one change.
- Add or update tests for logic in `internal/core`. They also run on Postgres: `HOLLR_TEST_PG=postgres://user:pass@localhost:5432 go test ./internal/core`.
- Any new interface text needs an Arabic entry in `web/app/js/i18n.js`, error messages from Go included. `go test ./web` lists what is missing. If you don't read Arabic, say so in the PR and someone will help.
- Check new layouts in both left-to-right and right-to-left (open your account menu at the bottom of the side rail and choose العربية).
- New dependencies need a good reason. Hollr aims to stay a single small binary.

## Translations

Strings are keyed by their English text in `web/app/js/i18n.js`. To add a language, copy the `ar` block, translate the values and add the language to the picker.

## Reporting security issues

Please don't open a public issue. See [SECURITY.md](SECURITY.md).

## Licence

By contributing you agree that your contribution is licensed under the [MIT licence](LICENSE).

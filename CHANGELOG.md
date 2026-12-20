# Changelog

## v0.0.8 - 2026-12-20

- Add `oidc.HasScope` for checking the scopes granted by a verified access token
- `oidc` bearer verification accepts a bare-origin audience with or without a trailing slash
- Fix a cancelled request making `oidc` bearer verification fail for other callers for ten seconds

## v0.0.7 - 2026-12-08

- Add `atproto` package for logging in to a PDS with an app password, writing and listing records, uploading blobs and making TIDs
- Fix `gio.RasteriseSVG` and `gio.Icons` filling `fill-rule="evenodd"` shapes solid

## v0.0.6 - 2026-11-29

- Limit how often callers without a valid token can make `oidc` token verification contact the provider
- Add `gio.ParseColor`, `gio.RGB` and `gio.WithAlpha` colour helpers
- Add `gio.Icons` for cached, optionally tinted SVG icon sets, and `gio.RasteriseSVG` for single SVGs, with stroke widths scaled to the drawn size
- Add `gio.Modal` for overlaying a panel on a scrim that blocks presses and scrolls beneath it
- Add `oidc.WithPocketID` for getting client-credentials tokens from Pocket ID
- Add `temporal.KeepWorkerRunning` for replacing a worker with a new one whenever it stops itself
- Add `postgres` package for applying embedded migrations, connecting a pinged pgx pool, and detecting unique violations

## v0.0.5 - 2026-11-29

- Add `irc.LightPalette` for numbered colours that stay readable on dark backgrounds, chosen with `irc.ParseFormatting(text, irc.WithPalette(irc.LightPalette))`

## v0.0.4 - 2026-11-27

- Add `temporal.RunWorker` for running a worker until its context is done or it stops itself
- Dependency updates

## v0.0.3 - 2026-11-21

- Add `file.WalkGitProjects` and `file.EnclosingGitProject` for finding git projects
- Add `http.ServeLocalListener` for serving locally on a listener the caller opened
- Add `smtp` package for sending mail bounded by a context
- Add `temporal` package for building Temporal client options with token credentials
- Add `text` package for line diffs, with context hunks and unified output
- `desktop.Launch` now takes its arguments as a slice, followed by options to connect the program's standard streams

## v0.0.2 - 2026-11-21

- Add `desktop` package for launching programs, opening URLs, the clipboard and per-user directories
- Add `file` package for atomic file writes
- Add HTTP serve and graceful shutdown helpers, including a local mode with a Host check
- Add `ui` package with relative time formatting
- `tailscale.NewServer` accepts a logger, and logs with `component=tailscale` instead of `source=tailscale` by default

## v0.0.1 - 2026-11-21

_Initial version, covering some OIDC functionality, Gio utilities, IRC formatting and tailscale serving_
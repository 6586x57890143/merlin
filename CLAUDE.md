# CLAUDE.md

## What this is

`merlin` is a production-grade, modular Discord bot (Go 1.27, disgo, pgx v5). Design doc: [`spec.MD`](./spec.MD); read §4 (security), §4a (commands/permissions) and §9 (milestones) before any non-trivial change. Built for a high-free-speech community exposed to weaponized mass reporting, so **fail-safe behaviour and defense in depth are requirements, not polish**.

This file is the rules. **[`docs/design.md`](./docs/design.md) is the why**: the bug behind each rule and the alternatives rejected, under the same headings. Read the matching section before changing how a subsystem behaves, and keep both in step.

## Commands

```sh
go build ./... && go vet ./...
golangci-lint run                             # CI's golangci-lint v2.13.1
go test ./... -race -cover -covermode=atomic  # matches CI (needs CGO_ENABLED=1)
go test ./internal/plugins/rotation/... -run TestRotateFullCycle -v
go test ./... -coverprofile=coverage.out && scripts/coverage-floor.sh coverage.out   # coverage gate
go test ./internal/... -run x -bench . -benchmem   # hot paths
go run ./tools/icons                          # redraw plugin icons
govulncheck ./...
```

Every package under `internal/plugins/` needs 70% statement coverage; older plugins are pinned at their coverage and may only go up.

`internal/settings` and `internal/storage` have Postgres tests (`internal/dbtest`) that skip without `TEST_DATABASE_URL`. Locally: `docker compose up -d postgres`, then `TEST_DATABASE_URL=postgres://merlin:changeme@localhost:5432/merlin?sslmode=disable go test ./internal/settings/... ./internal/storage/...`.

Local run: copy `.env.example` to `.env` and `config.example.yaml` to `config.yaml`, then `docker compose up --build` or `go run ./cmd/bot` (migrations run at startup).

CI (`.github/workflows/ci.yml`): vet, lint, race tests, govulncheck, gitleaks, Docker build, the prose check (no em dashes or curly quotes anywhere), a js/wasm build of `cmd/lab`, `scripts/check-contest.mjs`. Push to `main` builds a multi-arch image to GHCR and deploys via `docker-compose.prod.yml`.

## Architecture

### Plugin model

- Every feature implements `core.Plugin` (`Name/Init/Start/Shutdown`), registered in `cmd/bot/main.go`. **No dynamic loading.** All `Init`s before any `Start`; `Shutdown` in reverse; every lifecycle call under `recover()`.
- **Plugins never import each other.** They talk through `Deps`, the `core.EventBus`, or a narrow interface wired in `main.go` (`aimod.Jailer`, `aimod.History`, `aimod.Traffic`, `roles.SupportersFunc`).
- `EventBus.Publish` runs subscribers synchronously under `recover()`: don't block, don't publish/subscribe reentrantly under a lock.
- **Narrow interface seams**: a consumer defines its own minimal interface (`core.GuildAuthData`, `rotation.SettingsProvider`) instead of importing the concrete store. Prevents cycles (`core` never imports `settings`) and allows tiny fakes.

### Command & Permission Framework (spec.MD §4a)

- `core.CommandRouter` **alone** registers and dispatches slash commands: `Commands.RegisterCommand(pluginName, cmd)` + `HandleIx(top, path, PermSpec, handler)` in `Init`. Never add interaction handlers or bulk-overwrite yourself.
- **One top-level command per plugin.** Exceptions: `/config`, rapsheet's `/ban`, `/kick`, `/timeout`, and roles' `/zip`, `/unzip`, `/rezippening` (the owner's call: members type `/unzip` themselves). Not a precedent.
- **`PermSpec{Tier, Action}` is mandatory.** Zero tier fails `Finalize()`; above `TierPublic` needs an `Action`.
- `Authorize` order: (0) plugin enabled in guild; (1) deny list, beats everything but bootstrap; (2) tier: guild `RequiredTier` override else the spec's. `TierAdmin` = DB admin, bootstrap, or Administrator bit; `TierMod` = DB mod role or admin, no permission-bit shortcut; (3) allow list, additive.
- Only Mod/Admin overrides are honoured; resolve the effective tier **before** the public shortcut.
- Mutating admins, mod roles, tiers, allow/deny or toggles is `TierAdmin`. `validateTierChange` refuses lowering `config.mutate` below Admin.
- `default_member_permissions` stays **unset** on Mod/Admin commands. Exceptions set to `0`: `/statistics` (`TestCommandIsNotListedToTheServer`) and `/perf`.
- `adminconfig` can never be disabled; it and `help` are never offered as toggles.
- Commands register **per guild** from `GuildCreate`, which must never bail early: on settings refresh failure call `settings.Store.MarkStale` and continue; only rotation's `SyncGuild` is skipped (`RetryStale` reconciles).
- Every dispatch runs under `recover()`.
- State-backed options get autocomplete (max 25) **plus** a `list` subcommand. Channel/role/user options use native types (sole exception: `/rapsheet view`'s `user`, validated by `viewTarget`).
- **Discord limits are correctness constraints.** Known-slow work: `core.DeferResponse` then `FollowUpOK/Err`; anything else unanswered at 2s is auto-deferred by the router (`Ix.autoDefer`), which can't then open a form or go public, so slow public surfaces use `DeferPublic`. `core.TruncateEmbedField` (1024), `TruncateEmbedDescription` (4096). Repeated edits replace attachments. `validateCommandShape` checks limits at `Finalize()` because one bad definition silently fails the whole `BulkOverwrite`.
- Read arguments with `core.LeafArgs(i)`.

### On disgo (`internal/core/ix.go`)

- Interactions arrive as `*core.Ix` (string IDs, REST client with mentions off). Register with `HandleIx/AutocompleteIx/HandleComponentIx/HandleModalIx`; refuse with `Ix.Tell`. Gateway: `core.NewGateway`; lookups read `gw.Caches`.
- Every write the bot makes as itself goes through `discordguard` (`snowflake.ID`; `core.ID` parses a stored string, the guard refuses 0).
- Tests decode real interactions (`paneltest.IxCommand/IxClick/IxPick/IxSubmit`).

### Settings panels (`internal/core/panel.go`)

- Plugin settings are a **panel** (one Components V2 container from a bare top-level command, redrawn in place), not `configure` subcommands. Reference: `adminconfig/panel.go`. Moderation actions on a person stay commands.
- Layout: title and one `-#` line beside the mood thumbnail, body full width, `merlin_rule.png` gallery above the footer. Facts via `core.Readout` as a code block grid (labels in one column, values beside); it moves mention/timestamp/link rows under the grid itself, never hand-build one. `/help`'s command list is the same grid.
- **No session**: re-read everything each render; control state rides in the CustomID.
- `view:` = navigation at read tier, `set:` = mutation at mutate tier, both re-checked by the router; mutating controls drawn `Disabled` for anyone `Authorize` would refuse. Action names match the subcommands they replaced.
- Set pickers diff against **what was drawn** (`core.SelectDiff`), never current settings; each add/remove is its own call and audit line.
- A click redraws with a `Note` (`✓ ...`/`✗ ...`). Slow work: `DeferPanelUpdate` + `FollowUpPanel`.

### Plugin icons (`tools/icons`, `internal/core/emoji.go`)

- Every plugin has `assets/emoji/plugin_<name>.png` (`TestEveryPluginHasAnIcon`), drawn from 11x11 grids in `tools/icons/main.go`. Edit the grid and run `go run ./tools/icons`; never edit PNGs (`TestIconsAreOnTheirGrid`).
- `core.SyncEmoji` uploads missing icons as `<key>_<hash>` app emoji. Use `PluginEmoji/PluginComponentEmoji/PluginIcon`; before sync, headings fall back to text. Panels lead their title with the icon; the thumbnail stays the mood.

### The field guide (`internal/plugins/help`)

- **Every plugin implements `core.Helper`** (`TestEveryPluginHasAHelpPage`). merlin's voice: lowercase, first person, plain. Tiers from `CommandRouter.LeafTier`.
- Stateless; clicks on a posted guide answer privately. Disabled plugins: `off here` to admins, hidden from others.

### Observability (`internal/obs`, `/perf`)

- Always on, allocation-free: interactions per plugin (timed in `commands.go`), jobs as `job <kind>`, REST per route plus rate-limit wait (`obs.Limiter`).
- `/perf` is the bootstrap operator's alone (TierAdmin + identity check, permissions 0).
- `MERLIN_DEBUG_ADDR` (pprof + flight recorder) **refuses non-loopback addresses**; use `ssh -L`.

### Self-serve, DB-backed config

- `config.yaml`/`.env` are bootstrap only: token, app ID, DSN, log level, `MERLIN_BOOTSTRAP_ADMIN_USER_ID` (comma separated; each always `TierAdmin`; `Permissions.IsBootstrapAdmin`).
- Everything guild scoped is in Postgres via `settings.Store`, cached per guild, refreshed on mutation, invalidated by `core.EventConfigChanged`. Admins configure through Discord, never host files.
- `/config setup` creates nothing on its own: pickers for existing things, optional create buttons, state re-derived each render. `/config import` is a one-time explicit YAML migration.
- `config.Loader.OnReload` hooks run outside the write lock, only for valid reloads.

### Scheduler (`internal/scheduler`)

- Recurrence is a `core.Schedule` (`IntervalSchedule`/`CalendarSchedule`), `next_due = Next(last_run)`, persisted per `guildID:name`. Never type-switch on the kind.
- Tunables live in the const block in `scheduler.go`; no inline literals.
- Runs bounded by `jobTimeout`; bookkeeping uses a **detached** context (`context.WithoutCancel`).
- Runtime-varying jobs must `Unregister` (reconcile pattern). A never-seen job is due at once; `Seed(ctx, key, now)` after `Register` to wait a period.
- **A job exists only where it has work** (`reconcileSweepJob`, `reconcileNoticeJob`, rapsheet sweep, statistics backfill, funding poll).

### Channel Rotation (`internal/plugins/rotation`)

- `reconcile(guildID)` diffs DB settings against registered jobs, from `SyncGuild` and `EventConfigChanged`. Don't also call `SyncGuild` after a mutation.
- Each cycle re-derives every step from live Discord/Postgres state so a crash self-heals, including after the archive (`archivedChannelOrigin`). Replacements match name **plus** category.
- **New channel first**: create and populate the replacement before touching the original. The reveal/archive swap is deliberately serial.
- `restorePosition` runs **after** the archive, is non-fatal, skipped on the resumed path.
- Retention deadline is **re-derived every sweep** (`archiveDeadline`: `ArchivedAt` + the slot's current `RetentionHours`, via `rotation_archives.rotation_id`); `delete_after` is a fallback. nil = keep forever; moving an archive out of its category = keep it.
- **A deleted rotating channel removes its slot** (`forgetGone`): Unknown Channel on the preflight fetch, or on posting the heads-up, removes the rotation (archives kept), which drops its job and heads-up; any other failure retries. Its card names the slot by archive and interval too, since a deleted channel's mention shows as #unknown.
- `rotation-sweep` exists only where there are rotating channels or pending archives; a failed lookup leaves it as is.
- `interval_minutes`, floor `minRotationInterval` (1h). `core.ParseFlexibleDuration` takes m/h/d.
- **Disclosure** (`full|cadence|retention|generic`) maps to six voice keys via `introKey` (key and vars together); `plainRetentionNotice` honours it. Closed set (validation, normalization, CHECK); unreadable = `full`. `archive_visibility: whitelist` accepted, no longer offered.
- **Heads-up**: `notice_lead_minutes` (default 10, 0 off, below the interval), `ColorWarning` embed, countdown via `NextDue`. Claimed in `rotation_notices` (`ON CONFLICT DO NOTHING`) **before** posting; none when overdue or under a minute out; `generic` gets no countdown. `reconcileNoticeJob` assumes `p.mu` is held.
- Member-facing durations are prose (`humanDuration`); admin/audit ones compact (`core.FormatDuration`).

### Audit and status rendering (`internal/audit`, `adminconfig/status.go`)

- Automated actors pass `core.ActorSystem` ("merlin (automatic)" via `core.FormatActor`).
- `core.MentionUser/Channel/Role` at the call site; they return `""` for `""` (load bearing). ID lists as `[%s]` of `core.MentionRoles/MentionUsers`, never `%v`.
- Every entry is a `cygnet/ledger` card (`audit.toEntry`, `ledger.Render`). Call sites write `key=value`; `toEntry` makes fields. New shape = new row in `TestEveryCallSiteShapeIsAValidEntry`.
- `audit_log` is a per-guild sha256 chain (migration 0047); legacy columns still written.
- Runs of one action by one actor batch into one self-editing card (`ledger.Batcher`).
- `audit.actions` maps action to title/colour (`humanize` fallback, `ColorInfo` default); `*.dryrun` wears `MoodIdle`.
- **The audit post uses the raw REST client, not `discordguard`** (posts while paused/dry-run), `AllowedMentions` zeroed.
- `scheduler.alert(jobKey, failures, cause)` posts an embed with a truncated error field.
- `/config status` caps names at `maxMentionsListed`, tracks severity while building (never by scanning for glyphs), truncates its description.
- **An audit failure never fails the operation.** Log and continue.

### Mood icons (`internal/core/embeds.go`)

- Mood thumbnail is **derived from the embed colour** (`moodForColor`); override only with `core.WithMood`.
- Attachments are derived from the finished embed (`core.EmbedFiles`), never hand-listed.
- `NewEmbed`: no footer, no timestamp, `merlin_rule.png` image unless set. `NewLandmarkEmbed` clears the thumbnail.

### merlin's voice (`internal/voice`)

- Every member-facing message comes from here. Lines are data (`lines/*.yaml`); the contract is code (`keys.go`: register, **required placeholders**, length, fallback).
- `loadCatalog` refuses to boot on: missing required placeholder, **any placeholder outside the required set** (keep `spec.optional` empty on rotation keys), unbalanced braces, fewer than 8 lines, duplicates, em dashes/curly quotes.
- Playful keys span calm to blunt by band; `moderation.*` is warm, never witty.
- Depend on `voice.Source`. `Line` never errors; `""` means say nothing. Generators pass output through `Validate`. Pin `voice.WithRand` in tests that read a line.
- `PERSONA.md` is the brief. Operator sticky messages and admin panels are **not** voiced.

### Temporary Role Management (`internal/plugins/roles`)

- Own store (`role_jails`, `role_grants`). Per-guild `roles-sweep` every minute.
- **Release/expiry fire on their own timers** (`release.go`, `time.AfterFunc`), armed wherever `release_at`/`expires_at` is written and by the sweep within `armLookahead`. Timers re-read the row; `releaseJail`/`revokeGrant` `claim` it; a miss returns `errReleaseInProgress`. Drop a row only on Unknown **Member**, never Unknown Guild. `ForgetGuild` disarms.
- **Jail is role-based**: one `GuildMemberEdit` to the shared marker role plus roles the bot can't manage (kept, reported). Visibility from the marker's channel overwrites (`jailchannels.go`); **Sync every channel** recomputes them, also on first marker creation.
- Marker denies only where they do something (`markerOverwrite`): skip rooms whose **channel-level** @everyone already denies View (+Connect); delete merlin-shaped ones there; leave edited ones.
- No member-level jail overwrites. `clearMemberJailOverwrites` checks every channel on release/transfer for `jailMemberShape` only; sync clears leftovers only where the audit log says merlin wrote them.
- **A marker never gets more than an ordinary member on an allowlisted channel** (`memberBaseline` = @everyone + `member_role_id`, `desiredOverwrite`). Withheld bits go in the deny. Merge `(existing.Allow|wantAllow)&^wantDeny`. `restrictedBits` denied on allowlisted rooms. Changing the member role re-syncs both markers.
- **`applyJail` records before it strips**, rolling back on failure. Drop the cached marker ID only on `ErrCodeUnknownRole`.
- **Confused deputy**: sweep and `/roles release`/`revoke` re-fetch the member; marker or granted role missing = already handled, untrack without restoring.
- **Jail survives rejoin**: `JoinedAt` after `JailedAt` (+`rejoinGrace`) re-applies the marker without rewriting snapshot or `ReleaseAt`; `MarkJailApplied` answers each rejoin once. `HandleMemberJoin` closes the window with `GUILD_MEMBERS` (intents follow the portal via `core.Probe`).
- **No `GuildMemberRemove` handler in roles, deliberately**: the row must survive leaving (`evasion_test.go`).
- Grant/revoke `TierAdmin`; jail/release `TierMod`. `CanModerate` gates jail.
- **Bulk jail** (`bulkjail.go`): up to five `User` options or `/roles jail-role` (`TierAdmin`), both via `jailMany`; one `roles.jail_bulk` entry. `partitionByRank` before `resolveJailRole`. Over `maxBulkJailTargets` (raw count) refuses; `membersWithRole` returns `complete=false` on truncation.
- **Absent targets** (`resolveTargets`): a row only if `GET /users/{id}` confirms the account; other failures fail. No DM or announcement; audit `roles.jail_pending`/`vacation_pending`. In-effect is derived live.
- **Supporters** (`supporters.go`): merlin creates her own Supporter role per guild; `roles-supporters` (10 min) mirrors `cygnet.supporters` as timed grants, only adds and re-dates later, never converts a hand-given role, skips jailed members, publishes `core.EventSupportersJoined` for first grants, DMs a reminder a week before expiry (claimed in `supporter_reminders` first).

### Scripts (`internal/scripts`)

- Small per-server behaviours as Go code in the owning plugin, **off by default**, toggled by `/<plugin> scripts set` (`TierAdmin`, warns), stronger than admins while on. Unreadable switch = off. Definitions are code, never commands.
- **vacation**: a `role_jails` row whose `jail_role_id` is the vacation role; the kind is **derived** (`sentenceFor`), never stored; only words and ledger kind branch (`sentence` table). The role is never created. Visibility via `visibilityMarker`/`syncAllVisibility`, synced only on enable, role config, allow/disallow, `sync-channels`. Transfers strip to the new marker **first**, then `TransferJail`; `detectManualTransfer` handles hand swaps; `JailAutomatic` on a vacationer moves them to jail for the later end. The switch gates only the command.
- **zip** (`script_zip.go`): a `role_jails` row on **merlin's copy** of the guild's ziploc role (`copy_role_id`), never the original (staff's permanent bag). The copy mirrors the original's channel overwrites each run but only `zipSafePerms` of its permissions and allows, and **always holds Use Application Commands** (`zipCopyPerms`; no mirrored deny on it): `/unzip` is the way out. **Deleting the copy lets everyone in it out** (`emptyBag`); no new copy until it is empty; nobody is moved between bags. The **rezippening** (`roles-rezip`, Monday 05:30 UTC, only while on, not before `first_run_at`, not past `rezipLateness`, not where roles is off) bags access-role holders quiet for the window per statistics (`roles.Activity`), never bots, staff (mod roles, `zipStaffPerms`), anyone in staff's own bag, anyone seeing a channel merlin can't (`canView`), or anyone serving something; any release of a zip counts as unzipping; automatic paths refuse while the zip config is unreadable (`errZipUnknown`). **Refuses** unless statistics covered the whole window (no empty day), saw somebody, and the member list is complete. `/unzip` opens only `selfUnzippable` rows (copy + `ActorSystem` + `rezipReason`), decided under the claim (`unzipGuard`, `zipGap`); a mod's `/zip` is undone only by `/roles release`. **Not a sanction**: no rapsheet, DM or announce; a jail from the bag is fresh (`sentenceFromZip`); aimod declines a mod's `/zip` (`errHandZipped`) and never ends a zip. Bagged posters get an hourly `/unzip` nudge. Countdown gif anchored to render time, plays once.
- **eternal-role**: rows in `script_eternal_roles`, added only by owner or operator (`canDefineEternal`). `enforceEternalRoles` re-derives from live state: give back, recreate from the stored copy, or copy above an edited role. The copy is captured once at `eternal-add`; second add refused; disabling keeps rows. Yields to jail. Never compares position.

### AI Moderation (`internal/plugins/aimod`)

- Needs `MESSAGE_CONTENT`; without it commands register, nothing is scanned, `/aimod status` says so.
- **The ladder**: rung 0 free skips; rung 1 regex table (tokens, phishing, SSN, slurs); rung 2 cheap batched model; rung 3 better model, one message, full policy and context. **Rung 2 can only flag. Delete/rewrite needs rung 3 above `actThreshold`. A failed deep pass acts on nothing.**
- Rung 1 slur hits get a second look (`secondlook.go`): the deep model sees only the matched words and can only route *to* the model rungs; failure leaves the hit. Whole-word slurs (`wholeWordSlur`) are never sent. `acrossWords` refuses cross-word matches, retrying inside the first word.
- Rung-1 readers see folded text (`fold.go`), applied inside the readers.
- Rung 1 is gated (`gate.go`); **the gate may never change an answer** (`gate_test.go`). `HandleMessage` reads rung 1 once.
- The hard-slur block runs **ahead of `shouldSkip`**, obeys mode off and hate_speech off, takes the early path only when the slur is the whole hit, logs `aimod: hard slur`.
- `nWordShape`, `hiddenSlur`, `looseSlur`, `nearNWord`: check every new entry against a 370k-word English list. Their hits go to the deep pass regardless (`withSlurHints`).
- **Policy** is `policy/*.yaml`, each with `violations` **and** `not_violations` (validated at boot). `child_safety` cannot be disabled, humour is no defence, `validateCalibration` refuses loosening examples; `calibrationPreamble` carries the same carve-out (`TestCalibrationPromptCarriesTheSameChildSafetyRule`).
- Fast prompt: one `short` line per enforced bucket; full policy only to the deep pass. `temperature: 0` always.
- **Budget**: exact cost from responses (OpenRouter `usage.cost`, OrcaRouter `usage.cost_usd` via header, in `chatOnce`). Book usage even on parse failure. Unreadable spend fails **closed**. Over cap: rungs 0-1 only, one audit entry a day.
- **Every model call goes through `paidChat`**, never `p.client.Chat`: `maxPaidCalls` slots, allowance reserved, cost booked; no call until a failed receipt lands.
- **Cost-drain**: `userMeter` ceilings (`scanCeilings`, `maxUserDeep`); over the deep ceiling = flagged, never dropped. `similarSpam` skips near-copies, yields to `mustScan`; `forgetSimilar` on a confirmed violation.
- **Sanctions use jail** via `aimod.Jailer` (`roles.JailAutomatic`), duration from severity, doubling per prior in `repeatWindow`. Priors from the rapsheet (`aimod.History`), falling back to `CountSanctions`, never zero. Sanction row written whether or not the jail lands; reversed incidents don't count.
- **Never aimable at staff**: `CanModerate` with nil actor; `timeoutMember` refuses owner/Administrator/Moderate Members/Manage Messages, failing closed. `/aimod moderate-me` only waives the rank check; only bootstrap adds others. Bootstrap is never sanctionable.
- **Member opt-out** (`optout.go`): guild switch off by default, flipped only by owner/operator (`ownerOrOperator`); members opt only themselves. Opt-out = exempt role (`scanExempt` atop `scan`), still under the slur block and **`mustScan`**. Switch off keeps the list. The DM mentions opt-out only where offered.
- `/aimod status` is paginated and stateless; every page wears the report's severity; clicks `core.DeferUpdate`.
- **Rewrite** = delete and repost via webhook as the author; resolve the webhook **before** deleting; mentions zeroed; "edited by merlin" marker with a random code for `/aimod why`. Failure after the delete becomes a removal (`rewriteFellShort`, `aimod.rewrite_failed`); too long = removal decided before deleting.
- **Verdicts are re-checked before acting** (`revision.go`): per-message lock, discard on edited text, `stillActs` re-reads gate and config, only moves an action down.
- **Reposting for another plugin goes through `aimod.Repost`** (`repost.go`), never a webhook of its own: it holds the message's lock, reads the live message first, posts before deleting, and scans the repost as the author's message. A verdict on the original follows the move (`moved`), by removal unless the repost is already its rewrite (softened, word list, slur swap). `Policy` sends the original to the deep pass; `child_safety` is never reposted.
- `Ask` takes a `Reserve`: the share of the cap past which only moderation may spend.
- **Dedupe** keys clears on words+reply; a confirmed violation is reused only for the same author and reply target, else it's a `confirmHint` to a fresh deep pass.
- **Record the incident before touching the message.** Evidence retention re-derived at prune from `aimod_config`.
- **Guild word list** (`wordlist.go`) is house style: `BucketWordList`, outside `AllBuckets`, never sanctions or reaches the rapsheet; run over model rewrites before `redactSlurs`.
- Config is cached (`cachingStore`, `configTTL`); **every new `Store` setter must invalidate**.

### Rung 1.5: the local triage model (`triage.go`)

- Per-guild logistic regression predicting **rung 2's output**. Only skips or passes; never flags or acts.
- Online training from fast-pass verdicts, **nothing retained**; `aimod_triage` holds only weights.
- Fails toward scanning: `triageWarmup` 500, `triageSkipThreshold` 0.02, `neverSkipPattern` and `hiddenSlur` vetoes before the model, `triagePosWeight` 12, `triageSampleRate` 5% of skips still scanned.
- `triage_mode` off/shadow/on, default shadow; counters run in every mode.
- The skip sits ahead of `userMeter.allowScan`, behind the dedupe lookup.
- Weights saved every 500 examples and on `Shutdown`; a wrong-length blob is refused.

### Two gateways (`provider.go`)

- `providerSpec` is a two-row table (OrcaRouter default, OpenRouter fallback), not an interface. nil = OpenRouter on `c.base`.
- **The gateway is derived from which key is stored** (`route`), never a column; key form infers it from the prefix.
- OrcaRouter: singular `model`, cost header required, free-tier 429s not retried (`freeRateLimited`).
- **Only the deep rung falls over** (`escalate`).
- OrcaRouter has no ZDR: `strictPrefs` false, `chatOnce` strips the provider block, `/aimod status` says so (`privacyLine`).
- OrcaRouter "free" means no fees, not free models: never tell a guild it cannot run out of credit.

### The tip jar (`funding.go`, `erc20.go`)

- **The bot holds no key and moves no money.** Automated: balances, burn, runway, a daily `aimod.funding_low`.
- Gauge reads the routed gateway: `KeyInfo` (OpenRouter `GET /key`) or `OrcaBalance` (same struct, cents). Free tier has no balance.
- OpenRouter `limit_remaining` is **key allowance** against `limit`, not account balance. A 402 sets `paymentRefused`, shown separately, never zeroing the allowance; on status it empties the paid meter and suppresses runway. An accepted paid call clears it.
- **An address selects a family, not a chain** (`familyFor`): `0x` = all EVM rails summed, `T...` TRON, 32-byte base58 Solana.
- `fundingRail` (verified chain facts, contracts checked live for `symbol()`/`decimals()`) is separate from `topUpChains` (dated merchant config).
- **A partial read is never booked**: `Balances` is all or nothing.
- Per-rail breakdown in `aimod_funding.balances`; public view shows non-zero rails and the explorer link.
- JSON-RPC errors arrive with HTTP 200; parse `uint256` with `math/big`; no web3 dependency. `MERLIN_RPC_<CHAIN>` and `MERLIN_TOKEN_<CHAIN>_<ASSET>` set together.
- **Only owner or operator sets the address** (`canSetFunding`); any admin may `clear`. Audit names both addresses; public view warns for 24h.
- Donations are balance deltas; first poll is a baseline; a fall is a withdrawal. `aimod_funding` is separate from `aimod_config`. Funding job not `Seed`ed.
- `funding/show` is the one public answer (`core.DeferResponsePublic`); mentions zeroed. Addresses, balances and warnings are code-authored, not voiced.
- Face follows the credit gauge (`tipJarMood`). `/aimod funding` needs a redesign; not a reference.

### Translation (`internal/plugins/dragoman`)

- Detect, translate, repost. The model call and the swap are aimod's (`Engine`: `Ask`, `Repost`); dragoman has no key, budget or webhook of its own. Off per guild by default; needs Message Content.
- **The gate is free and says no to English** (`gauge`): most letters in a foreign script, two common words of one language (by hand, and `words.txt`; romanized Hindi/Urdu by hand only, romanized Persian by `finglish.go`) outnumbering English ones, one of them in a short message that is mostly not English, or three words in five (three at least) that aren't English (`english.txt`, `slang`); `borrowed` phrases don't count; a member confirmed speaking a language in the last 10 minutes, or a reply to a message that `leaning` reads as one, needs less, down to a lone word no list knows. Add a word only if `TestEnglishCostsNothing` still passes. `strong` evidence is never skipped and never left on one no; `weak` is.
- **Romanized Persian is read by sound** (`finglish.go`): `fold` makes one word of its spellings, then a word, a noun with an ending or a verb pattern matches; it counts only where it outnumbers plain English beside it, words the two spell alike counting for neither. `latinPersian` is added to the prompt only where `leaning` says `fa`.
- **`judge` decides what is published**: confidence 0.8, a real non-English source, every masked token back exactly once, no new link or mention, bounded length. Anything else leaves the message alone.
- **The ladder** (`rungs.go`): gate, then the learned pre-filter (weak evidence only; aimod's triage model lent by `Unlike`/`Teach`, taught by the model's own answers), then one `Brief` call, then one careful call only if `doubt` finds something. A doubt costs a call, never a publishable translation. The model is the guild's pick or aimod's deep stack; a pick needs a zero-retention endpoint (`aimod.Prices`). **No free models**: none that can answer keep nothing.
- `dragoman_usage` is what translation itself cost, per rung and day; the aimod budget is both plugins' together and the panel labels it so.
- Links, mentions, emoji and code blocks that name their language go to the model as tokens (`mask.go`); no IDs are sent. A `span` or an untagged block is translated, backticks kept: members write whole messages in them.
- Harm is judged against the guild's enforced policies and softened in the same call, by aimod's rewrite rule; the policy goes to `Repost`, so the original is still judged.
- Budget: `reserve` 0.8 of aimod's cap, 20 a member per 10 minutes, two channels a guild at once, one at a time per channel so order holds.
- Attachments and stickers keep the original, with the translation beneath.
- The audit log keeps the original text (`dragoman.translated`), left out where `evidence` is 0. `dragoman_translations` holds IDs only, so an author can take a repost down.
- **Member controls** (`/dragoman delete` on your own, `/dragoman opt-out`) are off until an admin turns them on; off keeps the opt-out list and reads it nowhere. Mods can always delete. **aimod's opt-out is from moderation and does not stop translation.**
- **Dialects** (`dialects.go`, picked at `/dragoman settings`, `dragoman.dialects` `TierAdmin`): any language to any English, one row each; none is Standard American English. A dialect is a **second call** over the finished translation, chosen by code from the detected language (`languageKey` folds nb/nn, tl); a failed one posts the plain translation and shows on the panel. The audit names a dialect only where it was written.
- A dialect's prompt is a **guide** (`guide.go`): data a model writes, held by `validate` (shape, length, no links or tokens; a bad line costs that line), rendered by code. **No word in a guide, name or note is filtered**; what is written with one is (`judgeStyle`, then `Repost`). `fairPlay` and the no-added-meaning rule are in every rewriting prompt and never in a guide. AAVE comes written (`builtin`).
- **Guides improve by tournament** (`improve.go`): a rival rewritten from the champion's faults, both tried on `bench` sentences neither was tuned on, judged blind in both orders; it wins on `winMargin` and on losing no meaning, or on being no worse where an admin asked. A round that changes nothing doubles the wait. At most `tendMax` a guild a day, none past `tendReserve` of the budget. **No member's words ever reach a guide, its reviser or its judge**; real use contributes counts only. Every write is guarded by `version` and name.
- **Another bird's message** (`fleet.go`, `merlin.translate` on cygnet's link): a bird that posts a member's words itself (skua's whispers) asks, and gets the text back to edit in place. Signed or attested callers only; the guild's switch, exempt channels, opt-outs, held state, member limit and gate apply as to a message; output goes through `aimod.Publishable`; child safety comes back empty. Audited with `via`; no `dragoman_translations` row. merlin posts nothing for it.

### Recaps (`internal/plugins/recaps`)

- `/recap show` posts what happened over the last 12 to 24 hours. The call is aimod's (`Engine.Ask`, `reserve` 0.8, `Brief`: without it a thinking model spends the whole token ceiling or the timeout on a busy day and answers nothing); off per guild by default; needs Message Content.
- **Nothing members write is stored.** History is read over REST on request (`read.go`) and dropped after posting; `recaps_runs` holds counts, IDs and cost only. Never add a column, log line or audit field that carries message text.
- **Only what the recap's own readers can read** (`audience.go`). **Any channel may take a recap and any channel may go into one**; the one rule is `within`: everyone who can see the posting channel can read it, checked Discord's way for each kind of member that can differ: no role or the member role, plus any one or two roles that an overwrite on either channel names, or one per kind of the roles granting viewing at guild level that neither names (`kinds`), or a member an overwrite names. A reader needs only View on the posting channel; a source needs View and history. NSFW sources (forums by field) only into NSFW channels. Threads follow their parent, archived public ones of every readable channel included (`archivedBudget`); private threads never. A channel merlin herself may not read (Missing Access or Permissions, `unreadable`) is skipped, not a failed read. Roles unreadable = nothing read (`errNoAccess`). Left-out channels, their threads and the channels of a left-out category are never requested; a channel whose last message predates the window is never paged.
- Reading keeps people's messages only (bots cost no cap), at most `maxPerChannel`/`maxPages` a channel, busiest channels first, stops starting channels at twice `maxMessages` and keeps the newest `maxMessages`; any cut says "partly read".
- **The noise filter is free and decides what a model sees** (`filter.go`): bots, webhooks, system types, forwards, opted-out members, bot commands (`commandRe`; greentext is talk; reactions or a reply override), repeats, and filler under three words drop (a filler reply stays: "yes" to a question is the answer); two reactions or an answer from someone else keep anything. Score = words, then `2*log2(1+reactions)` and `1.5` a reply. Reactions are the top single emoji, so one member can't fake a room; opted-out members' replies count for nothing.
- **Size follows what happened** (`cluster.go`): conversations split on `burstGap`; substantive = 3 messages and 2 people, or `heavyReactions` on one. The last 12 hours if they hold `recentEnough`, else 24. `tierFor(conversations, kept)`: none is `quiet` (**no model call**, a voiced line), then by conversations **or** kept messages (one channel busy all day is one conversation by the clock), `light`/`normal`/`busy` set highlights, characters sent and a roomy token ceiling (thinking counts against it; the prompt sets the length).
- `pack` gives each conversation room by weight; people go by their names (`nameAlias`: lowercased letters and digits, unique, `u<n>` when nothing usable or no letter; the legend adds the name as shown and the username where they differ) and messages as `m1`; messages left out between two sent lines are marked `(n not shown)`. **Every reply says whom it answers**: `(to m9)` if sent, else `(to kiwi: "quote")` from Discord's `referenced_message` (people only; opted-out = `(to someone)`). `pack.grounds` is who each ref shows taking part (author, mentioned, answered). `parse` drops aliases and refs that weren't sent and highlights citing nothing; `pack` sends no IDs (mentions become aliases, channels names, `unmention`). `tidy` strips links (bare ones too, `bareLink`), raw mentions, emoji (`noEmoji`) and refs, defuses `@everyone`, escapes markdown, straightens punctuation, makes people non-pinging mentions, braced, `@` or bare (a bare name that is also a word in `internal/english` stays a word), **only where the highlight's refs ground them** (anyone else is "someone"; the headline may name whoever a kept highlight may), folds runs of "someone" into "others", drops bare message refs, then clips, at the last sentence when that keeps most of it; then every line through `Engine.Publishable`.
- **Every answer is checked against what it cites** (`check.go`): a second `Brief` call sees each highlight with only its cited lines, `checkContext` neighbours from the same conversation and what they answer, and corrects or drops what those lines don't show. Its answer goes through `parse` like any; a failed or unreadable check leaves the answer as written; a check that drops every highlight is `errUnusable`, never quiet. Teaching reads the writer's answer (`o.written`), so a topic the check dropped is not taught as noise. The check's cost is the recap's. The audit line says what it did (`check=`, `checkSummary`: rewrote and dropped counts, or "not run"), the only accuracy measure kept, and it holds no text. Whole highlights only, to `descriptionRoom`; one jump link each, and the prompt is told the room left for words (`textRoom`).
- **Every recap shows its cost** in the footer, and every paid call is booked, posted or not. The panel totals today, 30 days and the average.
- A posted recap is booked at once (`bookRun`), before teaching and the audit, so a vote a moment later finds it. One recap per guild at a time (`claim`, which also holds `Shutdown`; none starts once it has begun); asking inside `fresh_minutes` in the same channel shows the last one there privately, free. **Cost is capped for a public command** (`limited`): one new recap per member per fresh window, counted only once one posts, `maxDaily` paid calls a guild a day, unreadable spend refuses, and no budget means nothing is read. Only cheap checks run before `DeferPublic`; if the router auto-deferred first (`Ix.AutoDeferred`), nothing is written, since a recap for everyone must not be the asker's alone. A channel no recap can land in is refused in the follow-up. Written on its own goroutine (`writeTimeout`). "Quiet" is said only of a window read to the end, where some active channel showed messages (`errUnread`; `unseen`), and after a call only if the model offered nothing; highlights offered and all dropped is `errUnusable`. Booking is deferred before `compose`, so a panic after the call still books it. Toggling publishes `EventConfigChanged` (Perms).
- `recaps.show` is `TierPublic` with an action, so a guild can raise it. Settings `TierAdmin`; `/recap opt-out` takes only the caller's own words out.
- **The prompt learns: feedback proposes, a blind tournament decides** (`improve.go`). Recaps carry useful / not useful and a noise pick (`recaps.vote`, public, one row a member a recap, `recaps_feedback`). After `proposeAfter` marks from at least `minVoters` distinct members, with learning budget left, at most every `proposeEvery` (the attempt starts the wait, however it ends; `Stamp` and `Propose` take only if nothing moved since the config was read, so a reset wins), one call rewrites the guild's **notes** from the current ones and the titles of past recaps **read back from Discord** (`titles`), only of recaps posted where ordinary members read (`openChannels`; a staff-room or jail recap is for its readers and teaches nothing), with their votes. **No member's words reach the reviser and nothing but the notes is stored**; `validNotes` drops lines with IDs, mentions, links or braces and keeps at most `notesLines`/`notesMax`; its errors never quote a note. The rewrite is a candidate: on the next recap, at most every `playEvery`, under `learnReserve` and only with time for two more calls, the same window is written with it too and a judge that never sees the notes picks a or b, order by `coin`; both recaps must pass `publishable` (an unpostable side loses unjudged); it becomes the notes only if it wins (a tie keeps the old), and the winner's recap is posted. Feedback counts from the last change of notes (a win or a reset) or the last tournament, never from an attempt; a member's noise pick replaces their last, and they are told what stands (a code-authored fact line, like the footer); what they said before the notes last changed or the last tournament is cleared, not carried past it; feedback counts only on recaps posted in the window, and the thresholds hold for the recaps the reviser is actually shown. The judge reads both sides as they would be posted (`judged`, aliases, no IDs), each with what it cites (`cited`, the check's `evidence`), counts each side's errors, and **code decides** (`verdict`): fewer errors wins, the judge's preference only breaks a tie; a verdict without both counts is none. No votes while recaps are off. A champion that said quiet is judged like any other. `writeTimeout` leaves room for a tournament. `Settle` takes only the candidate that competed and says whether it did (only then is it audited); any failure leaves the champion and marks the day played. Learning's cost, a tournament's included, is booked as its own rows (`tier = learning`, not counted toward `maxDaily`, apart on the panel) and the footer says how much of a recap's cost was learning.
- aimod's lent triage (`Unlike`/`Teach`, use `recaps`) may drop only `weak` messages (no reactions, no answers, short), and is taught by conversation: the weak messages of one a posted highlight rests on were worth it, of one the model saw, had room for and wrote nothing about were not; topics cut for length or crowded out at the cap are not taught. A folded run is never weak.

### The browser lab (`cmd/lab`, `internal/lab`, `web/lab`)

- merlin's real packages compiled to WebAssembly. **The lab reimplements nothing**: it calls the same functions the bot does (`rotation.RetentionNotice`, `HeadsUpNotice`, `ValidateChannel`, `core.IntervalSchedule.Next`, `voice.Validate`).
- Logic in `internal/lab` (native tests), glue in `cmd/lab` (`js && wasm`), driven by `scripts/check-lab.mjs`. No TinyGo.
- `scripts/build-lab.sh` copies `wasm_exec.js` from `GOROOT`; it and `lab.wasm` are gitignored.
- **No authentication, deliberately.**
- `internal/config` reload files are tagged `unix`/`!unix`; no GOOS filename suffixes there.

### Contests (`internal/plugins/contest`)

- Four phases on one per-guild `contest-tick`; entries are posts in a merlin-created forum; the Cloudflare Worker `contest` serves gallery and ballot.
- Discord hosts the files; `media_url` is a cache refreshed from the starter message before its `?ex=` expiry (`soonestExpiry`, `dueForRefresh`, `refreshMargin`, `refreshFallback`, `refreshFloor`) for 30 days after close (`artRefreshWindow`), not for cancelled contests.
- No gateway intent, but needs the portal's Message Content toggle; `ErrNoMessageContent` fails loud.
- Entries re-derived from active **plus archived** threads (`forumThreads`); withdrawal only while submissions are open, only for threads Discord says are gone, **before** the upsert loop.
- `noVotes`: nobody voted, nobody crowned.
- Phase moves claim first (`AdvancePhase`); `finish` claims last and records `tally_error` on failure.
- The Worker is dumb storage: full snapshot pushes, no standings, three outbound calls, nothing inbound.
- Votes via Discord OAuth `identify guilds.members.read`; IDs HMAC-hashed on arrival (`TestTokenGoldenVector`, `check-contest.mjs`). `ballotOpen` checks in the vote's own batch.
- Prize codes sealed with `internal/secret` in Postgres only, entered via modal; record, DM, wipe only on a landed DM; `/contest claim` is guild-scoped (`PrizesAwardedTo`).
- Pledges wait for mod approval; mods see `codeShape`, never the code. Reject wipes ciphertext in the same statement.
- Cancelling deletes nothing. No Worker URL degrades; no secret key refuses codes; Worker URL without link key refuses to boot.
- `web/contest` is one HTML file, no framework or build. Sprite cuts: never chroma key a sheet with alpha; gutters by alpha projection; names by image difference.

### Statistics (`internal/plugins/statistics`)

- Hourly buckets from the gateway (no text read), flushed every `flushEvery` as one `unnest` upsert; failed flushes put cells back (`pendingCap`); `Shutdown` flushes.
- Joins/departures counted with **no user id**. Names recorded as seen (`stats_users`, `stats_channels`), not looked up.
- `/statistics report` is operator-only; `daily`/`channels` are `statistics.view`. `daily`: two charts, never a shared y-axis; zero-fill days, pre-coverage days blank and shaded; partial days dimmed and out of figures.
- **Backfill is idempotent** (`backfill.go`): complete hours only, `SetHour` replaces, cursor-resumed, `backfillSlice` 5m runs, registered only while pending, stops before `live_since` truncated to the hour.
- Voice time from channel changes into `stats_voice_hourly`; mute/deafen ignored; `SyncVoice` seeds from `GuildCreate`.
- Heatmap GitHub-style (hourly up to a week, weekly beyond). `TestRenderSamples` writes to `ACTIVITY_SAMPLE_DIR`.
- Chat and voice listed separately. Partial windows say "counting began ..." in `ColorWarning`.
- Feeds aimod via `aimod.Traffic` only while aimod has no receipts.
- Retention per guild, re-read at prune, default 90 days, max ten years, no "forever".
- Card emoji are Twemoji from a pinned CDN path (`TestTwemojiKeys`).

### Rapsheets (`internal/plugins/rapsheet`)

- `rapsheet_entries` is the record; every write through `record()`. **Points frozen at write time**; automatic consequences and ladder rows score zero.
- Score decays (half-life 30d default); `ValidateBands` refuses a ban band without a duration.
- Ingestion via the bus (`EventModerationAction`/`Reversed`): dedupe on `(source, ref)`, drop own `ladderReasonPrefix` jails, write on a detached goroutine.
- `escalation_mode` off/suggest/auto; **auto never acts on a `command` entry**. `applyLadder` refuses bootstrap and staff. Suggestions are ledger rows; voided tipping entries withdraw them (`withdrawStaleSuggestions`); no mod channel = nothing recorded. Apply re-derives, claims, needs `TierAdmin` for a ban.
- Consequences: entry written, member told (before kick/ban), Discord asked, refusal voids the entry. `rapsheet-sweep` lifts served bans, untracks only on Unknown Ban.
- Client-side bans/kicks/timeouts come from `GUILD_AUDIT_LOG_ENTRY_CREATE` (needs View Audit Log); merlin's own skipped; timeout parser uses the injected clock.
- Case files: forum posts opened lazily on first entry, edits in place, best effort.
- **Alt hints never auto-link** (stored at 2, posted at 3). Linked accounts share one sheet.
- The model reads, never decides: `aimod.Complete` via `rapsheet.Reviewer`; prompts carry **no user ids and no message content** (tests grep).
- `/rapsheet me` hides notes, voids, ladder rows, links, moderator names. Sheets page by eight. `preview_test.go` writes to `RAPSHEET_PREVIEW_DIR`.

### Backing the birds (`internal/plugins/support`)

- Card words from `github.com/6586x57890143/cygnet/support`; layout is `core.Panel`. App emoji as a `Brand`; the owner named by mention, never a handle in the repo.
- `/support` is public, 10 minute per-channel cooldown (`claim`).
- Welcome cards from `core.EventSupportersJoined`, through `discordguard`, at most `maxThanked` names.

### Role menus (`internal/plugins/rolemenus`)

- Cards members pick their own roles from: `buttons|dropdown|reactions`, mode `toggle|one|add_only`. Built on `/rolemenus settings`; never imports roles (`Sentences` seam, `roles.Restricted`).
- A menu's definition is one JSONB `spec`, saved whole under a **version check** (`ErrConflict`); the banner lives apart, never on the click path.
- **Every pick goes through `apply`**, refusing whole or acting whole: throttle, `Restricted` (error = refused), requirements, cooldown, then `PickableRole` **at pick time** on every role added or taken. New roles first, then removals.
- `PickableRole`: manageable, not @everyone, no `elevatedPermissions`, **not a merlin mod role nor on any allow list** (`GrantedRoleIDs`). Also checked when an option is saved.
- The one-of record is written **before** roles move (unwritable = refused) and put back if nothing landed.
- CustomIDs carry menu ID and option **key**, never the message; keys are never reused (`LastKey`). A CustomID naming another guild's menu finds nothing.
- `one` menus keep `rolemenu_picks`: leaving keeps the row's time, so leaving never resets the cooldown; adopted rows switch freely.
- Picks use their own guard budget (`AddPickedRole`, `member.role.pick`), never jail's.
- Every edit is validated against Discord's limits (`validate`, `fits`) before saving; a card Discord refuses as invalid (50035) on redraw **undoes the edit**; any other redraw failure keeps it. A card deleted in Discord is forgotten, not an error.
- Dropdown cards carry a remove button (`clearKey`, "Leave" on `one`): a select can't be picked twice in a row. Picking the held option while holding another finishes a half-failed swap. A menu's requirement gates adding only. Chains never lead to a reaction menu.
- Banners are re-encoded with the stdlib (`cleanBanner`), stripping metadata; JPEG stays JPEG, GIFs keep their frames, counted from the block structure (`gifFrames`) **before** `DecodeAll`. A cleaned banner past `maxBannerBytes` is refused.
- Reactions: `GUILD_MESSAGE_REACTIONS` (not privileged); one map read on `byMessage` before anything; **the deny list by hand** (`AuthorizeMember`), since the router never sees them. Matched by custom emoji ID or by unicode without U+FE0F (`matchKey`). Seeded only when the emoji set changed (`seeded`). A refused reaction is taken back; a `one` swap takes back the old one.
- **Factions automation** (`factions.go`, `welcome.go`, `mod.go`): a holder of exactly one option with no record is adopted on sight (switches freely once); bulk adoption pages `GetMembers`, names multi-holders, strips nobody. On **`Strict`, posted** menus only (`enforced`), `HandleMemberUpdate` takes roles whose requirement is gone (`unmet`): answered from memory first, then after `requirementGrace` re-derived from `GetMember` under the member lock; skips members on hold, an unknown requirement counts as met, `stripBurst` per guild a window, records the one-of pick as left. Adopt/restore run detached (`longRun`, one per menu); restore re-reads each member under the lock. Newcomers (`rolemenu_welcome`) get a DM link (`SendWelcomeDM`), else one batched nudge (`welcomeBatch`) via `CreateMessageMentioning` (pings only them), both on the `message.welcome` budget, deleted after `welcomeLinger`; past `welcomeBurst` joins a window nobody is nudged; screening members are remembered at join (`passedScreening`, never `OldMember`); members already holding an option or with a record are skipped. `/rolemenus move|clear` (`TierMod`) check `CanModerate`, run `apply` with an actor (no throttle or cooldown, requirements hold, clock kept) and audit non-one-of changes.
- Member picks are not audited one by one (Discord's audit log gets `pickReason`); `one` joins, switches and leaves are, as `ActorSystem` so they batch, and every config change is.

### Security model (spec.MD §4)

- **A stale guild is its own state** (`settings.Store.Stale`): writes paused, plugins off except `Store.Recovery`, `ActionPolicy` returns `Unknown` (refused for all but bootstrap). Nothing stale is kept to answer with.
- Layered authorization on every command; `Permissions.CanManageRole` stops the bot touching roles above its own.
- **`CanModerate` on restrictive actions**: refuses admin-equivalent targets unless the actor is one, refuses bootstrap for everyone, fails closed, re-derives the Administrator bit from roles.
- Fail at boot, not silently: unset tier, missing handler, invalid command shape.
- **Only untrack on "gone", never on "failed"** (`core.IsUnknownResource`, a 100xx code).
- **Nothing merlin posts can ping**: guard senders force an empty parse list (`noPings`); a needed ping gets a named method with an explicit allowlist. Raw-client senders zero mentions themselves.
- `everyoneCanRead` answers yes when unsure; `/config status` re-checks every time.
- `GuildRoleDelete` prunes mod roles and allow/deny lists and drops cached marker IDs.
- Log IDs, not content. Self-throttle below Discord's limits (`channelCapHeadroom`).

## Conventions (CONTRIBUTING.md)

- Small PRs: one milestone or slice each (spec.MD §9). `main` is protected: review and all CI checks.
- Before a PR: vet, race tests, lint, the coverage floor, and the prose grep from `ci.yml`.

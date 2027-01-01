# Changelog

All notable changes are listed here. Versions follow [Semantic Versioning](https://semver.org); while
the major version is 0, a minor release may change configuration (each such change is called out).

## [Unreleased]

### Added
- Dependabot looks once a week for a newer GitHub runner for the images and proposes it with the version and the digest in one pull request. [docs/deploy.md](docs/deploy.md#when-a-new-runner-comes-out) says what to do with it.
- `/etc/runner-version` in every runner image holds the version of its runner.
- An alert when runners never come online: after `ALERT_FAILED_CYCLES` services of one pool in a row that ended, or used up `STARTUP_GRACE_SECONDS`, before their runner connected to GitHub, one alert names the pool, and one message follows when a newer runner comes online. A limit too small for the runner to start, or a broken image, used to create and remove services without end and without a word. No new setting and no new API call.

### Changed
- `image/Dockerfile` names the runner's version and digest in its `FROM` line, and the build fails when they do not belong together (Docker ignores the version when there is a digest). The build arguments `RUNNER_VERSION` and `RUNNER_DIGEST` are gone: **if you build from `image/` with them, change the `FROM` line instead**, since Docker only warns about an unknown build argument.
- When Railway does not accept `RUNNER_MEMORY_GB` or `RUNNER_VCPUS`, the error says `resource limits (RUNNER_MEMORY_GB, RUNNER_VCPUS)` before Railway's reason, and no pool creates more runners until the next cycle, which tries one again. Before, every queued job tried and failed in every cycle, at four Railway calls each. This holds for a limits call that fails for any reason, a Railway outage included.

### Fixed
- A runner whose container ended before it connected is removed from GitHub together with its Railway service. It used to stay registered and offline: about 30 an hour for one queued job under a limit too small to start or with a broken image, and every cycle read the longer list. A busy runner is never removed this way. When GitHub does not remove the runner, its service stays too and both are tried again in the next cycle; such a service takes no place under `MAX_RUNNERS`. One more GitHub call for each such runner, and no new setting.

### Security
- `examples/derived/Dockerfile` builds on v0.2.2, which holds runner 2.339.1. It built on v0.1.0, whose runner 2.338.0 gets no more jobs from 4 January 2027, 16:53 UTC. **If you made an image from this example and its `BASE` is still v0.2.1 or older, build it again before then:** copy the new `BASE` line, version and digest, into your Dockerfile, then push the image under a new tag and point `RUNNER_IMAGE`, or the pool's `image` in `RUNNER_POOLS`, at it.

## [0.2.2] - 2027-01-01

### Security
- **Urgent: move every pool to the images of this release before 4 January 2027, 16:53 UTC.** From then on GitHub gives no more jobs to runner 2.338.0, which is in every image published up to v0.2.1, in all variants. A pool still on one of them starts runners that get no job, and its jobs stay queued. The images now hold runner 2.339.1. Set `RUNNER_IMAGE`, or each pool's `image` in `RUNNER_POOLS`, to the new version and redeploy the controller. No setting changes. **If you have an image of your own, build it again on the new base:** change the version and the digest in its `FROM` or `BASE` first, since an unchanged copy gets the old runner again (the `BASE` in the `examples/derived/Dockerfile` of this release is v0.1.0, which is too old as well), then push it under a new tag and point the pool at it. If you build from `image/` yourself, take the new `image/Dockerfile`. [docs/deploy.md](docs/deploy.md#when-the-runner-in-an-image-gets-too-old) says how to see this coming next time.

### Changed
- The runner no longer brings Node 20 ([actions/runner#4836](https://github.com/actions/runner/pull/4836)). An action that asks for `node20` (or `node16`, `node12`) still runs, on Node 24, and `ACTIONS_ALLOW_USE_UNSECURE_NODE_VERSION`, which kept it on Node 20, is gone. So is the annotation that named such actions. Steps that call `node` themselves use the Node that the job installs, as before.

## [0.2.1] - 2027-01-01

### Security
- `examples/derived/Dockerfile` installs Bun 1.4.5 and Node.js 22.24.0. Bun before 1.4.4 has an out-of-bounds write in its brotli decoder ([GHSA-663w-cv8g-jj2p](https://github.com/advisories/GHSA-663w-cv8g-jj2p)), and Node.js 22.24.0 fixes four high severity advisories (CVE-2026-143941, CVE-2026-143942, CVE-2026-143943 and CVE-2026-143948). **If you made an image from this example, rebuild it:** copy the new `NODE_VERSION`, `NODE_SHA256`, `BUN_VERSION` and `BUN_SHA256` into your Dockerfile first, since an unchanged copy installs the old versions again, then push it under a new tag and point `RUNNER_IMAGE`, or the pool's `image` in `RUNNER_POOLS`, at it. The published images keep neither Bun nor this Node.js: the `pg` build uses it once to install the Playwright browsers and deletes it.

### Fixed
- Jobs that `max-parallel` or a concurrency group holds back no longer fill the pool with idle runners and starve the other scopes, but for one spare runner per held-back scope. Busy runners take places too, so even fewer such scopes than `MAX_RUNNERS` can fill the pool, and another scope then waits until a job ends or a spare is replaced. GitHub lists them as queued, so each got a runner that could not get a job but was never surplus either. Now a runner that stays idle for longer than `IDLE_TTL_SECONDS` next to jobs queued for as long shows they are held back: the scope keeps one spare runner, the others go, and newer jobs still get a runner each. When spares are taken one after another, the scope gets more again. The `cycle` log line names the scopes in `held_back`. No new setting and no new API call.
- A free place is offered to a scope that is not held back before a held-back scope that has as many runners or more, wherever each is listed; a held-back scope with no runner at all keeps its normal turn. Before, the place of a replaced spare went to whichever came first in the configuration, so a scope listed after the held-back ones could wait for hours.
- A removal that GitHub refuses (the runner just turned busy) or that fails no longer makes room for a new runner, so a cycle does not go over `MAX_RUNNERS`.

### Changed
- `IDLE_TTL_SECONDS` counts from when the controller first sees a runner online, not from when its service was made, so a slow start is not read as idle time. A surplus runner stays that much longer, and after a controller restart the time starts again.
- A runner idle for five times `IDLE_TTL_SECONDS` is replaced even when jobs are queued, so one that is online but never gets a job does not keep a place until `MAX_JOB_MINUTES`.
- The controller is built with Go 1.27 instead of 1.24, which gets no security fixes any more. Building it from source needs Go 1.27 or later. No setting changes.

## [0.2.0] - 2026-12-22

### Added
- `RUNNER_MEMORY_GB` and `RUNNER_VCPUS` (optional): a memory and vCPU limit for each runner service, set through Railway's `serviceInstanceLimitsUpdate` after the service is created and before its first deploy. Unset (the default) changes nothing and makes no extra call. Each is independent; an unset one keeps Railway's per-service limit. If Railway refuses a limit, or does not confirm it, the service is deleted and the create fails like any other, so no runner starts without it. With either set, a job costs one more Railway call. One value applies to every pool.
- `RUNNER_POOLS`: one controller serves several runner images. It takes a JSON list of pools, each with a `label`, `image`, `prefix`, `max_runners`, `scopes` and an optional `region` (falling back to `RUNNER_REGION`). Each cycle reads every scope once, whichever pools list it, gives each queued job to the pool whose label it asks for, and plans each pool on its own, so a full pool never holds up another. The App's one webhook wakes the controller for a job of any pool, so a second image no longer needs a second controller that only polls and scans the same repositories again. Labels and prefixes must differ across pools. The single-pool variables (`RUNNER_IMAGE`, `RUNNER_SCOPES`, `RUNNER_LABEL`, `RUNNER_SERVICE_PREFIX`, `MAX_RUNNERS`) still configure one pool unchanged; setting them together with `RUNNER_POOLS` is refused. `MAX_CREATE_PER_CYCLE` applies per pool. docs/deploy.md describes moving from two controllers to one; the second-controller setup is no longer documented.
- The `sqlite3` command-line shell in every image variant, for tests and scripts that drive a SQLite database from the shell.
- `libssl-dev` in every image variant, so Rust crates that link OpenSSL (`openssl-sys`) build on the pool; the build checks that `pkg-config` finds it.
- The GitHub CLI (`gh` 2.102.0, pinned by version and sha256) in every image variant, so a job can open or comment on issues without a GitHub-hosted runner. Nothing is logged in: a job passes `GH_TOKEN`.
- A `php` image variant (`php-<version>`): PHP 8.3, 8.4 and 8.5 from the ondrej/php PPA and Composer, with `use-php <version>` to choose one without root. `shivammathur/setup-php` cannot run on the default images (it needs `sudo` and then waits instead of failing); the README lists which `setup-*` actions work.
- `RUNNER_REGION` (optional): the Railway region a controller creates its runners in, set per controller through `multiRegionConfig`. Unset keeps today's placement in the workspace's preferred region.
- `ALERT_FAILED_CYCLES` (default 3): after that many failed cycles in a row the controller alerts once (naming scopes unreadable that long), `/healthz` answers 503, and one "recovered" alert follows the next good cycle. `/healthz` also reports `last_success`, `consecutive_failures` and `unreadable_scopes`, the number of scopes the last cycle could not read. Since `/healthz` is public, it never names them (a private repository's name would leak); the names are in the log lines and the failing alert.

### Changed
- The webhook matches a job's labels without case, as GitHub and the job scan already do; a label written `Railway` in `runs-on` now wakes the controller too.
- A label of `self-hosted`, `linux` or `x64` is refused at start: every runner has those, so they cannot pick out a pool.
- A queued-job webhook starts a cycle after a 3 s debounce instead of a fixed 20 s; cycles still start at least 20 s apart (measured from the previous cycle's start).
- CI rebuilds the runner images only when `image/` changes and the controller image only when its Go code or Dockerfile changes, with a per-target layer cache; a version tag still publishes all three.

### Fixed
- The `redis` image, and `pg` with `REDIS_VERSION`, build again. Redis [revoked the signing key](https://github.com/redis/redis-debian#signing-key-change) these builds pinned (`5431 8FA4 052D 1E61 A6B6 F7BB 5F43 49D6 BF53 AA0C`) after it was compromised, and stopped serving it. The build now trusts the new key (`7D18 B311 8601 AE8E 7164 060C 1DAF BC58 6C45 B649`), kept in `image/redis.asc` and still checked by sha256, so no key is downloaded. **Replace older images:** every `redis-<sha>` image published before this release, and every `pg` image built with `REDIS_VERSION`, still trusts the revoked key for `apt-get install`. Rebuild images derived from them too. The published `pg` images hold no Redis key.
- A queued job whose run GitHub's `runs?status=queued` list leaves out gets a runner. GitHub left such a run out for 25 minutes on 2026-11-21 and its job never got a runner. Each cycle now also reads the 20 newest runs of each repository without the status filter, and serves the queued jobs of any run that is not completed and was not already listed. `/healthz` reports `unlisted_jobs`, the `cycle` log line carries `unlisted`, and each such job is logged at warn. If the extra read fails (a 5xx, or a 403 at the rate limit), the jobs from the filtered lists are still served: the failure is logged at warn with the repository and status, counted as `unlisted_read_failures` on `/healthz` and `unlisted_read_failed` on the `cycle` line, and does not fail the scope. On an idle repository the extra read is an unchanged `304`, which does not count against the rate limit.
- A scope in `RUNNER_SCOPES` that GitHub answers 404 for (a deleted repository, for example) no longer fails every cycle and turns `/healthz` 503: it is counted in `unreadable_scopes`, logged at warn once a cycle and left out of the failing alert, while the other scopes keep getting runners. After `ALERT_FAILED_CYCLES` cycles in a row such a scope raises one alert of its own, and one more when it reads again. When every scope answers 404 (the App uninstalled, for example), the cycle still fails. In an org scope, a repository or run that vanishes mid-cycle is skipped instead of hiding the whole org. Other GitHub errors still fail the cycle.
- `/healthz` answers at once while a cycle runs, with the previous cycle's status; it waited for the cycle to end (about a minute with many repositories) and health checks timed out.
- Jobs queued in a run that GitHub reports as `pending` (for example while it waits on a concurrency group) are served; the controller listed only `queued` and `in_progress` runs and left such jobs waiting forever.
- A controller whose every cycle failed kept answering 200 on `/healthz` and raised no alert.

## [0.1.0] - 2026-10-17

First release.

### Added
- Controller: one ephemeral Railway service per queued GitHub Actions job, with JIT runners for
  `org:` and `repo:` scopes, an HMAC-verified `workflow_job` webhook as a nudge and a poll as the
  truth, `/healthz`, and alerts for jobs queued with no runner coming.
- Reaping of finished runner services about a minute after their job ends, of runners that never
  came online, of idle surplus runners, and of services past `MAX_JOB_MINUTES`.
- `RUNNER_SERVICE_PREFIX`, so two controllers (two labels and images) can share one runner project.
- Runner image (`:vX.Y.Z`): the official actions runner on Ubuntu 24.04 with common build tools and
  shellcheck, without sudo or Docker.
- Postgres variant (`:pg-vX.Y.Z`): PostgreSQL 18, Playwright's Chromium and WebKit libraries and
  browsers, and `ci-postgres` for a per-job database.
- Versioned images on GHCR for every `vX.Y.Z` tag, besides the per-commit sha tags.

### Changed
- The default `RUNNER_LABEL` is `railway` (it was `railway-farzai` before the first release). Set the
  variable explicitly if your workflows use another label.

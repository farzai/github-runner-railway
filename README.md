# github-runner-railway

Autoscaling, ephemeral self-hosted GitHub Actions runners on [Railway](https://railway.com):
**one short-lived Railway service per job**. A small controller watches GitHub for queued jobs with
your label, registers a one-job (JIT) runner for each, starts it as its own Railway service, and
deletes the service when the job is over. Nothing is shared between two jobs.

```
GitHub App webhook (workflow_job)  -->  controller  -->  Railway API
                                          |   ^             |
                 poll queued jobs/runners |   |             v
                                          v   |      runner service (one per job)
                                        GitHub          run.sh --jitconfig  ->  one job  ->  exit
```

It is meant for **private repositories** of one owner or team. Read [Limits](#limits) and
[SECURITY.md](SECURITY.md) before you point it at anything else.

## How it works

* **One service per job.** A fresh container per job, so nothing a job leaves behind (processes,
  files, caches) reaches the next one.
* **Safe scale-down.** The controller deletes exactly the service it picked, and only after GitHub
  agreed the runner is idle (GitHub refuses to delete a busy runner). Services never restart.
* **Org and personal repositories.** `org:<name>` scopes get org runners in a dedicated runner group;
  `repo:<owner>/<name>` scopes get repository-scoped runners, which is what personal accounts need.
* **Webhook plus poll.** The webhook only wakes the controller; every `POLL_SECONDS` it reads GitHub
  and Railway afresh and reconciles: create a runner for every queued job no runner is coming for,
  remove finished, idle-surplus or overdue services.
* **Held-back jobs keep one spare runner.** GitHub lists the jobs that `max-parallel` or a concurrency
  group holds back as `queued`. When a runner has been online and idle for longer than
  `IDLE_TTL_SECONDS` next to jobs queued for as long, the controller counts those jobs as held back: the
  scope keeps one idle runner for the next job let through, its other runners go once they pass the
  limit, and the room under `MAX_RUNNERS` is free for other scopes. Jobs queued more recently still
  count one runner each. When the spare runners are taken one after another and none stays idle past the
  limit, the allowance doubles (2, 4, 8) until it covers the queue. A runner idle for five times the limit is
  replaced, in case it is one GitHub never gives a job. The `held_back` field of the `cycle` log line
  names these scopes. Busy runners and spares all count toward `MAX_RUNNERS`, so held-back scopes can fill
  the pool even when they are fewer than its places, and another scope then waits until a job ends or a
  spare is replaced. The place this frees is offered first to a scope that is not held back and has no
  more runners than the held-back one, wherever it is listed. Otherwise scopes take turns in the order
  of the configuration, and so does a held-back scope left with no runner at all, since only a runner
  can show that its jobs may start again. Which scopes are held back is kept in memory, so after a
  restart the controller learns it again.

| Path | What |
| --- | --- |
| `cmd/controller` | the controller binary (HTTP: `/webhook`, `/healthz`) |
| `internal/reconcile` | the pure planner: what to create and what to remove |
| `internal/ghapp` | GitHub App auth, queued jobs, runners, JIT configs (standard library only) |
| `internal/railway` | create, list and delete runner services |
| `internal/webhook` | HMAC-verified `workflow_job` receiver |
| `image/` | the runner image (`base`) and its Postgres + Playwright variant (`pg`) |

## Quick start

You need a GitHub organization or account you administer, a Railway account (a plan with enough
CPU and memory for your jobs; usage is billed), and the repositories you want to serve.

### 1. Two Railway projects

* **Controller project**: one service, the controller. It holds the GitHub App key and the Railway
  token.
* **Runner project**: nothing but the runner services the controller creates and deletes.

They are separate because services in one Railway environment share a private network: a job must
not be able to reach the controller. In the runner project create a **project token** (Project
Settings, Tokens) and note the project id and environment id.

### 2. The GitHub App

Create it by hand with exactly the settings below, or from the manifest in
[`docs/github-app-manifest.json`](docs/github-app-manifest.json) with GitHub's
[app manifest flow](https://docs.github.com/en/apps/sharing-github-apps/registering-a-github-app-from-a-manifest):

1. Edit the manifest: a unique `name`, your controller's webhook URL in `hook_attributes.url`, and a
   `redirect_url` you control. If you serve only `repo:` scopes, delete
   `organization_self_hosted_runners`.
2. Submit it as the `manifest` field of an HTML form POST to
   `https://github.com/settings/apps/new` (personal account) or
   `https://github.com/organizations/<org>/settings/apps/new`, and confirm on GitHub.
3. GitHub redirects to `redirect_url?code=<code>`. Within an hour, exchange the code:
   `curl -X POST https://api.github.com/app-manifests/<code>/conversions`. The answer holds the App
   `id`, the private key (`pem`) and the `webhook_secret`: put them straight into the controller's
   variables and do not keep them anywhere else.

The settings:

* Repository permissions: **Administration: Read and write** (to create and delete repository
  runners), **Actions: Read**, **Metadata: Read**.
* Organization permissions: **Self-hosted runners: Read and write** (only for `org:` scopes; leave it
  out if you serve only `repo:` scopes).
* Subscribe to the **Workflow job** event. Webhook URL: `https://<controller domain>/webhook`, with a
  webhook secret you generate.

Generate a private key, then install the App on the repositories (or organization) you serve.
Administration write is broad: install it on the repositories you serve when you can.

For an `org:` scope, create a dedicated runner group (Settings, Actions, Runner groups) limited to
the repositories you serve, with "Allow public repositories" off, and note its id.

### 3. Deploy the controller

In the controller project, add a service from the image
`ghcr.io/farzai/github-runner-railway-controller:<version>` (see [Versions](#versions)), give it a
public domain, port `8080`, healthcheck path `/healthz`, and the variables below. Put the domain into
the App's webhook URL.

```
GITHUB_APP_ID=123456
GITHUB_APP_PRIVATE_KEY=-----BEGIN RSA PRIVATE KEY-----\n...
GITHUB_WEBHOOK_SECRET=<the App's webhook secret>
RUNNER_RAILWAY_TOKEN=<runner project token>
RUNNER_RAILWAY_PROJECT_ID=<runner project id>
RUNNER_RAILWAY_ENVIRONMENT_ID=<runner environment id>
RUNNER_IMAGE=ghcr.io/farzai/github-runner-railway:<version>
RUNNER_SCOPES=repo:acme/app,repo:acme/api
RUNNER_LABEL=railway
MAX_RUNNERS=2
```

`/healthz` answers 200 once a cycle has completed, and 503 when the last cycle is older than three polls or `ALERT_FAILED_CYCLES` cycles in a row have failed. Its JSON: `last_cycle`, `last_success`, `consecutive_failures`, `unreadable_scopes`, `services`, `queued`, `unlisted_jobs`, `unlisted_read_failures`, `error`. `unlisted_jobs` counts the queued jobs the last cycle found only through the unfiltered run list, because GitHub's `status=` filter left their run out; each one is also logged at warn with its repository and job id, and the `cycle` line carries `unlisted`. `unlisted_read_failures` counts the repositories whose unfiltered run list the last cycle could not read (a 5xx, or a 403 at the rate limit); those repositories are still served from the filtered lists, each failure is logged at warn with its repository and status, and the `cycle` line carries `unlisted_read_failed`. `/healthz` is public, so `unreadable_scopes` is only how many scopes the last cycle could not read; their names are in the controller's log lines and in the failing alert, which only the operator sees. A scope GitHub answers 404 for (a deleted repository, a typo in `RUNNER_SCOPES`, or an App no longer installed there) is counted in `unreadable_scopes` and logged at warn each cycle, but does not fail the cycle; after `ALERT_FAILED_CYCLES` cycles in a row it raises one alert of its own, and one more when it reads again. When every scope answers 404 (the App uninstalled, for example) the cycle fails, since nothing can be served. Any other read error fails the cycle too. `github_rate_limits` shows the requests GitHub last reported left per installation account (a warning is logged once per window below a tenth). The log line `controller up` shows the scopes,
label, prefix, image and limits it runs with.

### 4. Use it in a workflow

```yaml
jobs:
  test:
    runs-on: [self-hosted, railway]
```

Always name your label: the runners also carry `self-hosted`, `linux` and `x64`, and a job that asks
for a label the runners do not have is not served. If you lint workflows with actionlint, declare the
label in `.github/actionlint.yaml`:

```yaml
self-hosted-runner:
  labels:
    - railway
```

Start with one repository and `MAX_RUNNERS=1`, watch a job go through, then add scopes and raise the
limits. [docs/deploy.md](docs/deploy.md) has the full guide, rollout and rollback.

## Configuration

| Variable | Meaning | Default |
| --- | --- | --- |
| `GITHUB_APP_ID`, `GITHUB_APP_PRIVATE_KEY`, `GITHUB_WEBHOOK_SECRET` | the App (the PEM may keep `\n` escaped) | required |
| `RUNNER_RAILWAY_TOKEN`, `RUNNER_RAILWAY_PROJECT_ID`, `RUNNER_RAILWAY_ENVIRONMENT_ID` | a project token, project and environment of the **runner** project (not `RAILWAY_*`: Railway injects those for the controller's own project, and the controller refuses to manage the project it runs in) | required |
| `RUNNER_POOLS` | several runner images on one controller: a JSON list of pools, see [Several pools](#several-pools). Set it instead of the five single-pool variables below | unset |
| `RUNNER_IMAGE` | the runner image, pinned to a version or digest (single pool) | required without `RUNNER_POOLS` |
| `RUNNER_SCOPES` | comma list of `org:<name>` and `repo:<owner>/<name>` that may get runners (single pool) | required without `RUNNER_POOLS` |
| `RUNNER_LABEL` | the `runs-on` label of the runners (single pool) | `railway` |
| `RUNNER_SERVICE_PREFIX` | Railway service-name prefix of the runners: a letter, a letter or digit, a dash, e.g. `rp-` (single pool) | `rr-` |
| `MAX_RUNNERS` | services at a time (single pool) | `8` |
| `RUNNER_REGION` | Railway region id for the runners, e.g. `us-east4-eqdc4a`, for every pool without a `region` of its own; the API's `regions` query lists them. Unset leaves placement to Railway (the workspace's preferred region) | unset |
| `RUNNER_MEMORY_GB` / `RUNNER_VCPUS` | memory (in decimal GB: `4` is 4,000,000,000 bytes) and vCPU limit of each runner service, e.g. `4` and `2` (fractions allowed), set before its first deploy; one value for every pool. Each is optional and independent: an unset one keeps Railway's per-service limit. If Railway does not accept a limit, the service is deleted, the create fails with `resource limits (RUNNER_MEMORY_GB, RUNNER_VCPUS)` in its error, and no pool creates more until the next cycle, so no runner starts without it. Whether Railway refuses a value above the plan's maximum or lowers it is not known. A cap too small for a build kills the job | unset |
| `RUNNER_GROUP_ID` | the dedicated runner group of org runners; required for an `org:` scope, and the Default group (1) is refused | none |
| `MAX_CREATE_PER_CYCLE` | services one pool creates in one cycle | `4` |
| `POLL_SECONDS` | polling period (a queued-job webhook wakes a cycle sooner: after a 3 s debounce, and at least 20 s after the previous cycle started) | `120` |
| `STARTUP_GRACE_SECONDS` | how long a registered runner may stay offline before its service is removed | `300` |
| `IDLE_TTL_SECONDS` | how long a surplus idle runner is kept, from when the controller first sees it online; also how long one must wait before the queued jobs beside it count as held back | `120` |
| `MAX_JOB_MINUTES` | job timeout; a service older than this plus 10 minutes is removed | `360` |
| `ALERT_QUEUED_MINUTES` / `ALERT_WEBHOOK_URL` | log an alert (and POST `{"text": ...}` to the URL) when a job waits this long with no runner coming | `5` / none |
| `ALERT_FAILED_CYCLES` | after this many failed cycles in a row: one alert (naming scopes unreadable that long), `/healthz` 503, and one "recovered" alert when a cycle succeeds again. A scope GitHub answers 404 for this many cycles in a row raises one alert of its own, and so do this many runner services of one pool in a row that ended before their runner came online (one more message follows when a newer runner does) | `3` |
| `PORT` | HTTP port | `8080` |

### Several pools

One controller can serve several runner images, each a pool with its own label, image, service-name
prefix, maximum and scopes. Each cycle reads every scope once, whichever pools list it, and gives each
queued job to the pool whose label it asks for. Each pool is then planned on its own, so a pool at its
maximum never holds up another. The App's one webhook wakes the controller for a job of any pool.

```
RUNNER_POOLS=[
  {"label":"railway","image":"ghcr.io/farzai/github-runner-railway:<version>","prefix":"rr-","max_runners":4,"scopes":["repo:acme/app","repo:acme/api"]},
  {"label":"railway-pg","image":"ghcr.io/farzai/github-runner-railway:pg-<version>","prefix":"rp-","max_runners":2,"scopes":["repo:acme/app"]}
]
```

* Every field is required except `region`, which falls back to `RUNNER_REGION`. An unknown field is
  refused, so a typo stops the controller at start.
* Labels must differ (compared without case, as GitHub does) and cannot be `self-hosted`, `linux` or
  `x64`. A job that asks for two pool labels fits no runner and is left alone.
* Prefixes must differ. The prefix rule (a letter, a letter or digit, a dash) means one prefix is never
  the start of another, so no pool lists or removes another pool's services.
* `RUNNER_POOLS` together with `RUNNER_IMAGE`, `RUNNER_LABEL`, `RUNNER_SERVICE_PREFIX`, `MAX_RUNNERS` or
  `RUNNER_SCOPES` is refused. Without `RUNNER_POOLS`, those five variables are one pool, as before.
* `MAX_CREATE_PER_CYCLE` applies to each pool, so N pools can create up to N times that many services in
  one cycle.
* Before you take a pool out, drain it: move its workflows to another label and wait until its services
  are gone. The controller no longer lists the services of a prefix it does not have.

## The runner images

| Image | Contents |
| --- | --- |
| `ghcr.io/farzai/github-runner-railway:<version>` | the official `actions-runner` (Ubuntu 24.04) plus git, curl, jq, python3, build-essential, pkg-config, libssl-dev, sqlite3, shellcheck, gh; no `sudo`, no Docker |
| `ghcr.io/farzai/github-runner-railway:pg-<version>` | the above plus PostgreSQL 18, Playwright's Chromium/WebKit system libraries and browsers (see `image/Dockerfile` for the pinned versions), and `ci-postgres` |
| `ghcr.io/farzai/github-runner-railway:sudo-<version>` | the base image plus passwordless `sudo` for the runner user (opt-in, see below) |
| `ghcr.io/farzai/github-runner-railway:php-<version>` | the base image plus PHP 8.3, 8.4 and 8.5 (ondrej/php PPA) and Composer, and `use-php <version>` to pick one; for PHP projects, since `setup-php` cannot run without sudo |
| `ghcr.io/farzai/github-runner-railway:redis-<version>` | the base image plus a pinned `redis-server` and `ci-redis` |

To serve more than one image, give each its own pool in `RUNNER_POOLS` (see [Several pools](#several-pools)):
one controller, one webhook, each pool with its own label and prefix.

The published `pg-` image has PostgreSQL 18 and no extensions. Build your own with another major and
PGDG extensions (all pinned, from the signed PGDG repository) and push it to your registry:

```
docker build --platform linux/amd64 --target pg \
  --build-arg PG_MAJOR=16 --build-arg PG_VERSION=16.15-1.pgdg24.04+2 \
  --build-arg "PG_EXTENSIONS=postgresql-16-partman=5.5.0-1.pgdg24.04+1" \
  -t ghcr.io/<you>/runner-pg16:1 image/
```

`PG_MAJOR` (16, 17 or 18), `PG_VERSION` (that major's exact PGDG package version), and
`PG_EXTENSIONS` (space-separated `postgresql-<major>-<name>=<version>`; anything else fails the build).
Find versions with `apt-cache madison` against PGDG, or in its package index. `image/smoke-pg.sh
<major> [extension ...]` checks a built image (CI runs it for 18 and for 16 with pg_partman).

In a job on the `pg` image, start a throwaway database inside the job's own container:

```yaml
runs-on: [self-hosted, railway-pg]
steps:
  - run: ci-postgres start app secret app_test   # user, password, database
  - run: npm test                                 # CI_POSTGRES_URL is set from here on
```

`ci-postgres` runs initdb as the runner user, listens on 127.0.0.1 only on a free port with fsync
off, masks the password, and writes `CI_POSTGRES_URL`, `CI_POSTGRES_PORT` and `CI_POSTGRES_DATA` to
`$GITHUB_ENV`. The server ends with the container.

### Redis

In a job on the `redis-` image (or a `pg` image built with `--build-arg REDIS_VERSION=<version>`, for
both), start a throwaway Redis the same way as Postgres:

```yaml
steps:
  - run: ci-redis start          # optional port; CI_REDIS_URL is set from the next step on
  - run: npm test
```

`ci-redis` runs `redis-server` as the runner user on 127.0.0.1 only (a free port unless one is given),
without persistence, waits until it answers `PING`, and writes `CI_REDIS_URL`, `CI_REDIS_PORT` and
`CI_REDIS_DIR` to `$GITHUB_ENV`; `ci-redis stop` shuts it down. Redis comes from packages.redis.io,
with the signing key pinned by sha256 and the version pinned in `image/Dockerfile`. The key is
`image/redis.asc`, fingerprint `7D18 B311 8601 AE8E 7164 060C 1DAF BC58 6C45 B649`.

### Your own image

Build a derived image `FROM ghcr.io/farzai/github-runner-railway:<version>` and add what your jobs
need at build time, so they need no sudo. [`examples/derived/Dockerfile`](examples/derived/Dockerfile)
pins its base by digest and adds a Postgres client of a chosen major, libcurl headers, a prebuilt shared library registered with
`ldconfig`, a CLI pinned by checksum, Node 22 with pnpm and bun, and Playwright browsers with their
system libraries; CI builds it on every change. Switch to `root` for the installs and end with
`USER runner` and `WORKDIR /home/runner`; keep the base's entrypoint (it reads
`ACTIONS_RUNNER_INPUT_JITCONFIG`, runs one job and exits). Push it to your registry and set
`RUNNER_IMAGE` to it.

### Which `setup-*` actions work

The default images have no sudo, and an action that shells out to `sudo` does not fail: it waits.

| Action | Default image | Why |
|---|---|---|
| `actions/setup-node` | works (verified on the pool) | downloads Node into the runner's tool cache, no root |
| `oven-sh/setup-bun` | works (verified on the pool) | downloads one binary into the home directory |
| `shivammathur/setup-php` | **hangs** (reproduced, see below) | runs `sudo` for apt, `ln` and `tee` on a self-hosted Linux runner |
| other `setup-*` actions | not verified here | test on the pool with a step `timeout-minutes` first; any that call `sudo` will hang the same way |

`setup-php` prints `sudo: a password is required`, then never returns; the job runs until its
timeout, which is how two PHP repositories each left four jobs running for 40 minutes. Put
`timeout-minutes` on the step and the job so a stuck action costs minutes, not an hour. For PHP
use the `php-<version>` image (target `php` in [`image/Dockerfile`](image/Dockerfile)): PHP 8.3, 8.4 and 8.5
and Composer baked in, and `use-php <version>` to pick one with no root and no `setup-php` step (plain `php` is 8.5, the newest installed). The opt-in sudo
variant below is the other route (setup-php can then run its apt steps); it is untested with
setup-php here and gives the job root in its container.

### The sudo variant (opt-in)

For workflows you cannot change yet (`sudo apt-get install`, `playwright install --with-deps`,
`ldconfig` in a step), the `sudo-<version>` image gives the runner user passwordless sudo. Each job
is its own container, so root stays inside that job's container and is gone when it ends, but the
job can now change anything in it, and the container still shares the runner project's private
network with concurrent jobs. Use it for private repositories only, in its own pool (its own label and
prefix in `RUNNER_POOLS`), and prefer a derived image where you can. The
default images stay sudo-free.

## Limits

* **Not for public repositories.** Runner services share a Railway private network, so a job from a
  public repository (anyone can open a pull request) could reach a concurrent private job. Serve
  private repositories only, and require approval for fork pull request workflows (SECURITY.md).
* **No Docker** (a Railway container has no daemon): no `docker build`, `docker://` actions, job
  `container:` or `services:`. Use the `pg` image or a hosted runner for those.
* **No sudo** in the default images, so `sudo apt-get install` fails: use `setup-*` actions, a derived
  image, or the opt-in sudo variant.
* **CPU and processes:** each container is capped by your Railway plan (for example 24 vCPU, 24 GB and
  about 1,000 processes and threads), or lower by `RUNNER_VCPUS` and `RUNNER_MEMORY_GB`. `nproc` shows the host's cores, not the quota; Node's
  `os.availableParallelism()` reads the quota. Pass explicit `-j`/worker counts to be safe.
* **Railway API:** 1,000 requests an hour per token. A job costs about four calls (five with
  `RUNNER_MEMORY_GB` or `RUNNER_VCPUS` set) and a cycle one, so roughly 230 jobs an hour at the
  default poll (190 with limits); every pool, and every controller sharing the token, shares that budget.
* **GitHub API:** 5,000 requests an hour per installation, shared by every scope of that installation
  (one access token per installation). Run and job lists are read with `If-None-Match`, and an
  unchanged list (`304`) does not count against the limit. Prefer `repo:` scopes for large organizations:
  the cache of unchanged lists holds 2,000 entries, four run lists per repository plus the jobs lists,
  so past about 500 repositories every read counts.
* **Cold start** is the Railway deploy plus the image pull: about 20 s when the host has the image,
  longer on a host's first pull of a large image (see `docs/spike.md`).

## Cost

Railway bills the CPU, memory and network the runner services actually use, plus a little for the
controller, which idles most of the time. A job costs roughly its duration times the CPU and memory it
uses; check your plan's prices. Keep `MAX_RUNNERS` and `MAX_JOB_MINUTES` as the real cap on spend.
Where memory is metered, `RUNNER_MEMORY_GB` also bounds what one runner can hold, the page cache of a
large build included. A build that reads and writes many files gets slower when the limit leaves little room for
that cache, and a slower job costs more of everything else, so compare a job's duration before and after.
Railway's usage limits are set per **workspace**, not per project, and reaching the hard limit takes
*every* workload in the workspace offline (Railway docs, usage limits, read 2026-10-17). Set a soft
limit (an email alert) for the runner fleet, and a hard limit only if the workspace holds nothing
else you need running.

## Versions

Releases are tagged `vX.Y.Z` (see [CHANGELOG.md](CHANGELOG.md)) and publish:

* `ghcr.io/farzai/github-runner-railway:vX.Y.Z`, `:pg-vX.Y.Z`, `:php-vX.Y.Z`, `:redis-vX.Y.Z` and `:sudo-vX.Y.Z`
* `ghcr.io/farzai/github-runner-railway-controller:vX.Y.Z`

Commits on `main` also publish images under the commit sha, but only for the images they change (docs/deploy.md says which sha is current). There is no `latest`:
pin a version (or a digest, `image@sha256:...`) so a runner never changes under you.

## Troubleshooting

| Symptom | Look at |
| --- | --- |
| The controller exits at start | its log names the missing or malformed variable (never its value) |
| `/healthz` 503 | no cycle has completed yet, the last one is older than three polls, or cycles keep failing (`consecutive_failures`, `unreadable_scopes`); the `cycle failed` log lines say why and name the scopes |
| `/healthz` 200 but `unreadable_scopes` above 0 | GitHub answers 404 for a scope (the warn line below names it): the repository was deleted, the name in `RUNNER_SCOPES` is wrong, or the App is no longer installed there. See the `scope not found on GitHub; skipped` warn line and the `not found on GitHub for N cycles in a row` alert, then fix or remove the scope. If every scope answers 404, the cycles fail and `/healthz` goes 503: check the App is still installed. A renamed or transferred repository answers a redirect instead, which fails the cycle until `RUNNER_SCOPES` has the new name |
| `/healthz` `"error": true` | the last cycle failed; the `cycle failed` log line says why (often a GitHub or Railway API error, which the next cycle retries) |
| A job stays queued, and its run is missing from `GET /repos/{repo}/actions/runs?status=queued` | GitHub's status filter sometimes leaves a queued run out. Each cycle also reads the 20 newest runs without the filter and serves their queued jobs (`unlisted_jobs` on `/healthz`, a warn line per job). A run pushed out of the 20 newest is never found that way: cancel it and re-run it |
| A job stays queued | the job's labels must all be among `self-hosted`, `linux`, `x64` and your label; its repository must be in `RUNNER_SCOPES` and the App installed on it; `MAX_RUNNERS` may be reached |
| How often cycles run, and what they cost | every cycle logs one `cycle` line: `duration`, `github_calls`, `railway_calls`, `created`, `reaped`, `held_back` (the scopes whose old queued jobs count as held back), `failed` |
| `cycle failed` with `resource limits (RUNNER_MEMORY_GB, RUNNER_VCPUS)` | Railway did not accept the runner limits, and its reason follows. The service was deleted and no pool creates more until the next cycle, which tries one again. If it goes on, unset both variables and redeploy the controller |
| Jobs stay queued while services come and go: `created` and then `reaping` with `container ended` or `never came online`, and no failed cycle | the containers end before their runner connects to GitHub: `RUNNER_MEMORY_GB` or `RUNNER_VCPUS` is too small for the runner to start, or the pool's image is broken. After `ALERT_FAILED_CYCLES` such services in a row, the alert `runner services in a row ended before their runner came online` names the pool. Look at a service's deploy log in Railway before it is removed, then raise or unset the limits, or set the previous image again |
| Runner services pile up | each should go about a minute after its job ends ("runner gone" in the log); check the Railway token can delete services |
| `docker: command not found` | expected: see Limits |

## Security

See [SECURITY.md](SECURITY.md).

## Develop

```
go vet ./... && go test -race ./...
docker build --platform linux/amd64 -t runner image/
docker build --platform linux/amd64 --target pg -t runner-pg image/
```

Contributions: [CONTRIBUTING.md](CONTRIBUTING.md). License: [LICENSE](LICENSE).

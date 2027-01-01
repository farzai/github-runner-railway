# Deploying

A step-by-step guide with placeholders. Replace every `<...>` with your own value; nothing here is
specific to one deployment. The README's quick start is the short version.

## The shape

| Railway project | Holds | Token |
| --- | --- | --- |
| **Controller project** | the controller service, which serves every pool | used only to deploy the controller |
| **Runner project** | nothing but the one-job runner services the controller creates and deletes | a project token, given to the controller as `RUNNER_RAILWAY_TOKEN` |

Keep them apart: services in one Railway environment share a private network, and a job must not
reach the controller (it holds the App key and the Railway token). Keep nothing else in the runner
project.

Serve **private repositories only** (see SECURITY.md). A pool is one label and one runner image, and
one controller serves every pool. Most setups need one pool; the optional Postgres pool is a second
entry in `RUNNER_POOLS`.

## Before the controller can start

1. **Railway.** Create the two projects. In the runner project, create a project token and note the
   project id and the environment id (Project Settings).
2. **GitHub App.** Create it from [`github-app-manifest.json`](github-app-manifest.json) or by hand
   (permissions and event in the README). Set the webhook URL once the controller has a domain
   (step 4), generate a webhook secret and a private key, and install the App on the repositories you
   serve (or the organization).
3. **Repository and organization settings.**
   * Settings, Actions, General: require approval for fork pull request workflows from all outside
     collaborators, in every repository and organization the App is installed on.
   * For an `org:` scope only: a dedicated runner group (Settings, Actions, Runner groups) limited to
     the repositories you serve, "Allow public repositories" off. Its id is `RUNNER_GROUP_ID`. A
     `repo:` scope makes repository-scoped runners and ignores the group.
4. **Images.** The published images are public on GHCR. If you build your own, make the package
   public or give Railway registry credentials.

## The controller service

In the controller project, a service from `ghcr.io/farzai/github-runner-railway-controller:<version>`
(a static binary on distroless, non-root, about 9 MB). Port `8080`, a public domain for the webhook,
healthcheck path `/healthz`, restart on failure.

| Variable | Value |
| --- | --- |
| `GITHUB_APP_ID`, `GITHUB_APP_PRIVATE_KEY`, `GITHUB_WEBHOOK_SECRET` | from the App |
| `RUNNER_RAILWAY_TOKEN`, `RUNNER_RAILWAY_PROJECT_ID`, `RUNNER_RAILWAY_ENVIRONMENT_ID` | the runner project |
| `RUNNER_IMAGE` | `ghcr.io/farzai/github-runner-railway:<version>` |
| `RUNNER_SCOPES` | `repo:<owner>/<repo>`, comma-separated; `org:<org>` only when every repository the App sees there is private |
| `RUNNER_LABEL` | your label, e.g. `railway` |
| `RUNNER_GROUP_ID` | the runner group id, for an `org:` scope |
| `MAX_RUNNERS` | start with `1` |
| `MAX_JOB_MINUTES` | at least your longest job's timeout |

Never put these values in a repository or a log. The controller exits at start when one is missing,
naming the variable only. Then set the App's webhook URL to `https://<controller domain>/webhook`.

`RUNNER_SCOPES` (or each pool's `scopes`) is the real guard of what a pool serves: the controller only
makes runners for the scopes it lists, and a `repo:` scope's runners can only be used by that
repository.

## The Postgres pool (optional)

For jobs that need PostgreSQL or Playwright's browsers, add a second pool to the same controller.
Replace `RUNNER_IMAGE`, `RUNNER_SCOPES`, `RUNNER_LABEL`, `RUNNER_SERVICE_PREFIX` and `MAX_RUNNERS` with
one `RUNNER_POOLS` variable that holds both pools (the controller refuses a mix of the two):

```
RUNNER_POOLS=[
  {"label":"railway","image":"ghcr.io/farzai/github-runner-railway:<version>","prefix":"rr-","max_runners":4,"scopes":["repo:<owner>/<repo>"]},
  {"label":"railway-pg","image":"ghcr.io/farzai/github-runner-railway:pg-<version>","prefix":"rp-","max_runners":2,"scopes":["repo:<owner>/<repo>"]}
]
```

| Field | Value |
| --- | --- |
| `label` | the `runs-on` label of the pool's jobs; each pool its own, e.g. `railway-pg` |
| `image` | the pool's runner image, pinned to a version or digest |
| `prefix` | the pool's service-name prefix, each pool its own, e.g. `rp-` (the controller lists and removes a pool's services by it) |
| `max_runners` | the pool's own maximum; a full pool never holds up another |
| `scopes` | only the repositories that need it; a repository in two pools is still read once a cycle |
| `region` | optional, e.g. `us-east4-eqdc4a`; unset takes `RUNNER_REGION` |

The App's one webhook wakes the controller for a job of any pool, so no pool works on polling alone.
Every other variable is shared (same App, same runner project and token). The README's "Several pools"
section has the rules.

A job there runs `ci-postgres start <user> <password> <database>` and reads `CI_POSTGRES_URL`
(README). The Playwright browsers of the version pinned in `image/Dockerfile` are baked in under
`PLAYWRIGHT_BROWSERS_PATH=/ms-playwright`, so `playwright install` of that version downloads nothing;
a job on another Playwright version downloads its own browsers into the same directory.

## Moving from two controllers to one

An older setup ran the Postgres pool as a controller of its own, with its own `RUNNER_LABEL`,
`RUNNER_SERVICE_PREFIX` and `RUNNER_IMAGE`, working on polling alone. To fold it into the main one:

1. Stop the Postgres controller (remove its deployment). Two controllers must never manage the same
   prefix at once.
2. Set `RUNNER_POOLS` on the main controller with both pools, each with the label, image, prefix,
   maximum, scopes and region it had (a controller's `RUNNER_REGION` becomes its pool's `region`),
   remove the five single-pool variables, and redeploy. Keeping the prefixes means the controller adopts
   the runner services already running.
3. Delete the Postgres controller's service once the main one shows both pools in its `controller up` log
   line and jobs of both labels get runners.

To go back, redeploy the previous controller image with its single-pool variables and start the Postgres
controller again.

## Rollout and rollback

1. Deploy with `MAX_RUNNERS=1` and one private pilot repository in `RUNNER_SCOPES`.
2. In the pilot repository, open a pull request that sets `runs-on: [self-hosted, <label>]` on one job
   (and declares the label for actionlint). Watch `/healthz`, the controller log (`created`, then
   `reaping ... runner gone` about a minute after the job), and the runner service appear and go.
3. Make every job you move Docker-free (no `docker://` actions, `docker` steps, `container:` or
   `services:`) and sudo-free.
4. Add repositories to `RUNNER_SCOPES` one at a time and raise `MAX_RUNNERS` to your parallel jobs.
   To cap each runner, set `RUNNER_MEMORY_GB` and/or `RUNNER_VCPUS` while `MAX_RUNNERS` is still `1`,
   run one job with the step `cat /sys/fs/cgroup/memory.max`, and compare the number with your limit
   before you widen it. The Railway dashboard shows the setting, not that it is enforced; the file shows
   what the container got, in bytes (GB is decimal, so `4` is about 4000000000; `max` means no limit). If the
   controller already serves live repositories, try the limit on a separate controller with a label and a
   `RUNNER_SERVICE_PREFIX` of its own, since the limits apply to every pool of a controller.
   * **Railway does not accept the limit** (the token may not set limits, for example): the `cycle failed`
     log line says `resource limits (RUNNER_MEMORY_GB, RUNNER_VCPUS)` with Railway's reason. Unset the
     variable at the first such line. Until you do, each cycle tries one service and no pool gets a runner;
     after `ALERT_FAILED_CYCLES` cycles the failing alert fires and `/healthz` answers 503. Whether Railway
     refuses a value above the plan's maximum or lowers it is not known.
   * **The runner cannot start under the limit:** no cycle fails. Services end and new ones are made, and
     after `ALERT_FAILED_CYCLES` of them in a row one alert says that they ended before their runner came
     online. Raise the limit or unset it.
5. **Rollback:** set the jobs' `runs-on` back to a hosted runner, stop the controller (remove its
   deployment or delete the service; `MAX_RUNNERS` cannot be 0), and delete any `<prefix>*` services
   of each pool left in the runner project.

## Upgrades

Pin both images to a release (`:vX.Y.Z`, `:pg-vX.Y.Z`) or a digest. To upgrade, change
`RUNNER_IMAGE` (or each pool's `image`) and the controller's image to the new version and redeploy the
controller; runners
already running finish on the old image. Read CHANGELOG.md for anything that needs a new variable.

### When the runner in an image gets too old

Each image holds one version of GitHub's runner, and GitHub stops giving jobs to a version some months
after its release. The jobs of a pool on that image then stay queued. A runner here lives for one job
and does not update itself in time, so upgrade before that day, and build an image of your own again on
the new base.

GitHub announces the day in the annotations of the jobs that ran on such a runner. Open a run on GitHub
and look at **Annotations** on its summary page, or ask the API with the id of a job:

```
gh api repos/<owner>/<repo>/check-runs/<job id>/annotations --jq '.[].message'
```

The line to look for:

```
Runner Version 2.338.0 will no longer be able to run jobs on January 4, 2027, please update your runner version.
```

With admin access to the repository you can also ask for the day of one version, `null` while none is set:

```
gh api repos/<owner>/<repo>/actions/runners/deprecations/<runner version> --jq .runtime_deprecates_at
```

### When a new runner comes out

For whoever maintains this repository or a fork of it. Dependabot looks once a week for a newer
`actions/runner` and opens a pull request that changes the version and the digest in the first `FROM` line of
`image/Dockerfile` (on a fork, turn Dependabot version updates on first). Do not leave it lying: GitHub stops
giving jobs to an old runner some months after its release. Merge or close the other Dependabot pull requests
too: when one is open for more than 90 days and nobody has acted on any in that time, GitHub
[pauses Dependabot](https://docs.github.com/en/code-security/reference/supply-chain-security/troubleshoot-dependabot/dependabot-updates-stopped)
for the whole repository, and no news of a new runner comes.

1. **Build.** Read the runner's release notes in the pull request and let CI build every image. The build
   fails when the version is not the one the digest holds. Add a line to `[Unreleased]` in CHANGELOG.md, then
   merge; the push to `main` publishes the images under the sha of that commit (`:<sha>`, `:pg-<sha>`, ...).
2. **Move one pool.** Set the `image` of your least important pool in `RUNNER_POOLS` to the new sha tag and
   redeploy the controller. Let it run real jobs, and check that they start, pass, and that their runners go
   away after them. If not, set the old image again and redeploy. With a single pool (`RUNNER_IMAGE`), do this at
   a quiet hour.
3. **Move the other pools** the same way.
4. **Release** (CONTRIBUTING.md), so that everyone else gets the new runner too. Then move the `BASE` in
   `examples/derived/Dockerfile` to that release, and rebuild your own images on it.

`cat /etc/runner-version` in an image prints the version of its runner.

## Which image tag is current

A push to `main` rebuilds the runner images only when `image/` changed, and the controller image only
when the Go code or its Dockerfile changed, so not every commit has every sha tag. The newest runner
image is the sha of the last commit that touched `image/` (`git log -1 --format=%H -- image/`), and
the newest controller image the last commit that touched `cmd/`, `internal/`, `go.mod` or
`Dockerfile`. A commit that changes only `ci.yml` rebuilds and tags all three. If an image build failed or was
cancelled and the next push did not touch that image's sources, that sha has no image: check the tag
exists (`docker manifest inspect ghcr.io/<owner>/<repo>:<sha>`) and re-run the failed workflow run if
not. Releases (`vX.Y.Z` tags) always publish all three; prefer those to sha tags.

## Rate limits and costs

See "Sizing" below. Railway's usage limits are set per **workspace**, not per project, and reaching the hard limit takes
*every* workload in the workspace offline (Railway docs, usage limits, read 2026-10-17). Set a soft
limit (an email alert) for the runner fleet, and a hard limit only if the workspace holds nothing
else you need running.

## Sharing the runner project with long-lived services

Runners can run in a project next to services that stay up, such as a shared CI database or a cache,
and reach them over the private network (`<service>.railway.internal`). The controller lists, counts
and deletes only services whose names are exactly `<a pool's prefix><6 hex>-<6 hex>`, the names
it makes; any other service, including one that starts with the prefix (`rr-postgres`), is never
touched (tested in `internal/railway`). Still:

* Pick prefixes no other service in the project uses, one per pool.
* Everything a job runs can reach those services, and any concurrent job can too: use this only for
  private repositories of one trust level, and give the shared services their own credentials.
* A shared database is state that outlives jobs: tests must clean up after themselves or use their
  own database or schema per job. The `pg` and `redis` images give each job its own server instead,
  with nothing shared, at the cost of a few seconds of start-up per job.
* The controller itself must still run in a different project (it holds the App key and the token).

## Sizing

* **`MAX_RUNNERS`** (a pool's `max_runners`): the most jobs you want running at once: for one repository, its widest matrix
  times the workflows that can run together; for several, the sum at your busiest hour. Each runner
  is a container with its own CPU and memory, so this is also your spend cap. Watch `queued` in
  `/healthz` and the `cycle` log line: jobs that wait while `services` equals `MAX_RUNNERS` (the sum of the pools' maximums) mean the
  cap is too low. Jobs held back by `max-parallel` also count in `queued` but need no more room: each
  repository or org with such jobs keeps one idle runner, which counts toward the maximum.
* **`MAX_CREATE_PER_CYCLE`**: how many runners one pool may start in one cycle, about the size of a
  burst (one push's matrix). Higher starts a burst faster but spends more Railway calls at once; N
  pools can start up to N times that many in one cycle.
* **Railway API**: per token, by plan: 100 requests an hour (Free), 1,000 (Hobby), 10,000 (Pro), plus
  10 (Hobby) or 50 (Pro) a second (Railway docs, public API, read 2026-10-17). The limit actually
  applied is in the `X-RateLimit-Limit` header of every answer; a Pro workspace was observed at 1,000 an
  hour for project tokens on 2026-10-17, so plan for the header, not the table. A job costs about four
  calls (create, configure, deploy, delete; a fifth, the limits, when `RUNNER_MEMORY_GB` or `RUNNER_VCPUS`
  is set) and every cycle one list call, whatever the number of
  pools; controllers that share a token share its budget. At 1,000 an hour and the default poll that is roughly 230 jobs an hour (190 with limits).
* **GitHub API**: 5,000 requests an hour per installation (more above 20 repositories), shared by
  every scope of that installation. A cycle reads, per repository, four run lists (`queued`,
  `pending`, `in_progress`, and the 20 newest runs unfiltered, since GitHub's status filter can leave
  a queued run out), the jobs of each active run and the runner list; unchanged lists come back as
  `304` and do not count. A repository with recent activity changes its unfiltered page, so that read
  counts once a cycle. When that unfiltered read fails (a 5xx, or a 403 at the rate limit), the
  repository is still served from its filtered lists for that cycle, and the failure is logged and
  counted rather than failing the scope. The cache of unchanged lists holds 2,000 entries, so past about 500
  repositories in one controller every read counts; prefer `repo:` scopes there. `/healthz`
  shows `github_rate_limits`, and a warning is logged below a tenth.
* **Railway per-service limits** (Railway docs, plans, read 2026-10-17): up to 48 vCPU and 48 GB per
  service on Hobby, 1,000 vCPU and 1 TB on Pro, 100 GB ephemeral storage, image size 100 GB on Hobby.
  A runner service gets the workspace's default per-service limit (observed: 24 vCPU, 24 GB and a
  limit of about 1,000 processes and threads, 2026-10-17). `RUNNER_MEMORY_GB` and `RUNNER_VCPUS` cap
  each runner service below that, before its first deploy. Size them for the heaviest job of every
  pool, since one value applies to all: a job that needs more memory than the cap is killed, and
  one that reads and writes many files slows down when the cap leaves little room for the page cache. Railway documents no limit on services per
  project; a fleet of a few dozen short-lived services at once has worked.

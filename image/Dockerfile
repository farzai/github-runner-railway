# The runner image: the official actions runner plus the tools workflows expect, with sudo
# and the docker group taken away. It has no docker: a Railway container has no docker daemon.
# The base is pinned by tag and by the digest of its multi-arch index. Keep both written out on this one
# line: Dependabot moves them together here (.github/dependabot.yml), and may not read them from an ARG.
FROM ghcr.io/actions/actions-runner:2.339.1@sha256:c42d2486c3e48af611257202bf1616cceaa916d5b56d5a1c84a5a138d206e84f AS upstream

# Docker ignores the tag when there is a digest, so a wrong pair would build without a word. This asks the
# runner for its version and compares. A stage of its own: base copies only its result, so an edit further
# down this file does not rebuild base.
FROM upstream AS runner-version
COPY Dockerfile /tmp/Dockerfile
RUN want="$(sed -nE 's/^FROM [^ ]*\/actions-runner:([^ @]+)@sha256:.*/\1/p' /tmp/Dockerfile)" \
 && got="$(env -u ACTIONS_RUNNER_PRINT_LOG_TO_STDOUT /home/runner/bin/Runner.Listener --version)" \
 && { [ -n "$want" ] && [ "$got" = "$want" ] || { echo "the FROM line says runner '$want', its digest holds '$got'" >&2; exit 1; }; } \
 && echo "$got" > /tmp/runner-version

FROM upstream AS base
COPY --from=runner-version /tmp/runner-version /etc/runner-version

USER root
RUN apt-get update \
 && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
      ca-certificates curl wget git git-lfs jq unzip zip xz-utils tar gzip openssh-client \
      build-essential pkg-config libssl-dev sqlite3 python3 python3-pip python3-venv \
 && rm -rf /var/lib/apt/lists/*

# shellcheck, so actionlint checks run: scripts instead of skipping them silently. Pinned release,
# verified against the digest GitHub publishes for the asset (the image is built for linux/amd64).
ARG SHELLCHECK_VERSION=0.11.0
ARG SHELLCHECK_SHA256=8c3be12b05d5c177a04c29e3c78ce89ac86f1595681cab149b65b97c4e227198
RUN curl -fsSL -o /tmp/shellcheck.tar.xz \
      "https://github.com/koalaman/shellcheck/releases/download/v${SHELLCHECK_VERSION}/shellcheck-v${SHELLCHECK_VERSION}.linux.x86_64.tar.xz" \
 && echo "${SHELLCHECK_SHA256}  /tmp/shellcheck.tar.xz" | sha256sum -c - \
 && tar -xJf /tmp/shellcheck.tar.xz -C /tmp \
 && install -m 0755 "/tmp/shellcheck-v${SHELLCHECK_VERSION}/shellcheck" /usr/local/bin/shellcheck \
 && rm -rf /tmp/shellcheck.tar.xz "/tmp/shellcheck-v${SHELLCHECK_VERSION}"

# The GitHub CLI, so scripts that open or comment on issues (gh issue create, gh api) run on the pool
# instead of needing a GitHub-hosted runner. Pinned release, verified against the sha256 in the
# release's checksums file (the image is built for linux/amd64). No token is baked in: a job passes
# GH_TOKEN itself.
ARG GH_VERSION=2.102.0
ARG GH_SHA256=bb766f710eef8ede859c18578c72c327597cd4c8a85b06001b1f3843c6019386
RUN curl -fsSL -o /tmp/gh.tar.gz \
      "https://github.com/cli/cli/releases/download/v${GH_VERSION}/gh_${GH_VERSION}_linux_amd64.tar.gz" \
 && echo "${GH_SHA256}  /tmp/gh.tar.gz" | sha256sum -c - \
 && tar -xzf /tmp/gh.tar.gz -C /tmp \
 && install -m 0755 "/tmp/gh_${GH_VERSION}_linux_amd64/bin/gh" /usr/local/bin/gh \
 && rm -rf /tmp/gh.tar.gz "/tmp/gh_${GH_VERSION}_linux_amd64"

# A job must not be able to become root or write the runner's own files as root.
RUN (deluser runner sudo || true) \
 && (deluser runner docker || true) \
 && rm -f /etc/sudoers.d/* \
 && (sed -i '/NOPASSWD/d' /etc/sudoers || true)

# The build fails here, not at the first job, if any of that did not take.
RUN ! id -nG runner | tr ' ' '\n' | grep -qxE 'sudo|docker|root' \
 && ! grep -rqs NOPASSWD /etc/sudoers /etc/sudoers.d \
 && for t in git curl jq unzip python3 gcc make sqlite3 shellcheck gh; do command -v "$t" >/dev/null || { echo "missing $t" >&2; exit 1; }; done \
 && pkg-config --exists openssl

COPY entrypoint.sh /entrypoint.sh
RUN chmod 0755 /entrypoint.sh

USER runner
WORKDIR /home/runner
ENV RUNNER_MANUALLY_TRAP_SIG=1 \
    ACTIONS_RUNNER_PRINT_LOG_TO_STDOUT=1
ENTRYPOINT ["/entrypoint.sh"]

# The Postgres variant (target `pg`, served by its own controller and label, e.g. railway-pg): the base plus PostgreSQL 18 and the
# system libraries Playwright's Chromium and WebKit need. Nothing runs at boot: a job starts its
# own server with `ci-postgres start` inside its own container, so no database is shared between
# jobs and none outlives one.
FROM base AS pg
USER root
ARG PG_MAJOR=18
# The live repository keeps only recent point releases; the archive keeps every one, so this pin
# still builds after it is pruned.
ARG PG_VERSION=18.6-1.pgdg24.04+2
# PGDG extension packages of the same major, each pinned: space-separated "package=version", e.g.
# "postgresql-16-partman=5.5.0-1.pgdg24.04+1". Empty by default.
ARG PG_EXTENSIONS=""
# sha256 of https://www.postgresql.org/media/keys/ACCC4CF8.asc (PGDG signing key)
ARG PGDG_KEY_SHA256=0144068502a1eddd2a0280ede10ef607d1ec592ce819940991203941564e8e76
ARG NODE_VERSION=22.24.0
ARG NODE_SHA256=d97f6cf3dcda8aac8401ffc168b0e6b6debb387a10816752e40e4bc88de33fa2
ARG PLAYWRIGHT_VERSION=1.63.0
RUN set -f \
 && for p in ${PG_EXTENSIONS}; do \
      echo "${p}" | grep -Eqx "postgresql-${PG_MAJOR}-[a-z0-9][a-z0-9.+-]*=[0-9][A-Za-z0-9.+:~-]*" \
        || { echo "PG_EXTENSIONS entry ${p} is not postgresql-${PG_MAJOR}-<name>=<version>" >&2; exit 1; }; \
    done \
 && curl -fsSL -o /tmp/pgdg.asc https://www.postgresql.org/media/keys/ACCC4CF8.asc \
 && echo "${PGDG_KEY_SHA256}  /tmp/pgdg.asc" | sha256sum -c - \
 && install -d /usr/share/postgresql-common/pgdg \
 && install -m 0644 /tmp/pgdg.asc /usr/share/postgresql-common/pgdg/apt.postgresql.org.asc \
 && echo "deb [signed-by=/usr/share/postgresql-common/pgdg/apt.postgresql.org.asc] https://apt.postgresql.org/pub/repos/apt noble-pgdg main" \
      > /etc/apt/sources.list.d/pgdg.list \
 && echo "deb [signed-by=/usr/share/postgresql-common/pgdg/apt.postgresql.org.asc] https://apt-archive.postgresql.org/pub/repos/apt noble-pgdg-archive main" \
      >> /etc/apt/sources.list.d/pgdg.list \
 && install -d /etc/postgresql-common \
 && echo "create_main_cluster = false" > /etc/postgresql-common/createcluster.conf \
 && apt-get update \
 && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
      "postgresql-${PG_MAJOR}=${PG_VERSION}" "postgresql-client-${PG_MAJOR}=${PG_VERSION}" \
 && if [ -n "${PG_EXTENSIONS}" ]; then \
      DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends ${PG_EXTENSIONS}; \
    fi \
 && rm -f /tmp/pgdg.asc
# Playwright's own list of system libraries for Chromium and WebKit, and its browsers, installed
# with a pinned Node and Playwright that are removed again: jobs bring their own Node
# (actions/setup-node).
RUN curl -fsSL -o /tmp/node.tar.xz "https://nodejs.org/dist/v${NODE_VERSION}/node-v${NODE_VERSION}-linux-x64.tar.xz" \
 && echo "${NODE_SHA256}  /tmp/node.tar.xz" | sha256sum -c - \
 && install -d /tmp/node && tar -xJf /tmp/node.tar.xz -C /tmp/node --strip-components=1 \
 && PATH="/tmp/node/bin:${PATH}" DEBIAN_FRONTEND=noninteractive \
      /tmp/node/bin/npx --yes "playwright@${PLAYWRIGHT_VERSION}" install-deps chromium webkit \
 && PATH="/tmp/node/bin:${PATH}" PLAYWRIGHT_BROWSERS_PATH=/ms-playwright \
      /tmp/node/bin/npx --yes "playwright@${PLAYWRIGHT_VERSION}" install chromium webkit ffmpeg \
 && chown -R runner:runner /ms-playwright \
 && rm -rf /tmp/node /tmp/node.tar.xz /root/.npm /var/lib/apt/lists/*
# The browsers of that Playwright version are baked in, so a job's `playwright install chromium
# webkit` finds them and downloads nothing. The directory belongs to the runner user: a job whose
# Playwright is newer than the image still downloads its own browsers there (one container, one job).
ENV PLAYWRIGHT_BROWSERS_PATH=/ms-playwright
# Redis too when REDIS_VERSION is set (empty by default, so the published pg image is unchanged).
ARG REDIS_VERSION=""
# sha256 of redis.asc, a copy of https://packages.redis.io/keys/deb (Redis signing key)
ARG REDIS_KEY_SHA256=55a8b326eaac745c3fdf3e3be75d3dde0190464efa02a66e192abefbd545accf
COPY install-redis.sh redis.asc ci-redis /tmp/redis/
RUN if [ -n "${REDIS_VERSION}" ]; then \
      REDIS_VERSION="${REDIS_VERSION}" REDIS_KEY_SHA256="${REDIS_KEY_SHA256}" bash /tmp/redis/install-redis.sh \
      && install -m 0755 /tmp/redis/ci-redis /usr/local/bin/ci-redis; \
    fi \
 && rm -rf /tmp/redis
COPY ci-postgres /usr/local/bin/ci-postgres
RUN chmod 0755 /usr/local/bin/ci-postgres \
 && ln -s "/usr/lib/postgresql/${PG_MAJOR}/bin/initdb" /usr/local/bin/initdb \
 && ln -s "/usr/lib/postgresql/${PG_MAJOR}/bin/pg_ctl" /usr/local/bin/pg_ctl \
 && ! id -nG runner | tr ' ' '\n' | grep -qxE 'sudo|docker|root' \
 && for t in initdb pg_ctl psql ci-postgres; do command -v "$t" >/dev/null || { echo "missing $t" >&2; exit 1; }; done
USER runner
WORKDIR /home/runner

# The sudo variant (target `sudo`, opt-in, private repositories only): the base plus passwordless
# sudo for the runner user, for workflows that run `sudo apt-get install`, `playwright install
# --with-deps` or `ldconfig`. Each job is its own container, so root stays inside that job's
# container; it still shares the runner project's private network with concurrent jobs.
FROM base AS sudo
USER root
RUN apt-get update \
 && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends sudo \
 && rm -rf /var/lib/apt/lists/* \
 && echo "runner ALL=(ALL) NOPASSWD: ALL" > /etc/sudoers.d/runner \
 && chmod 0440 /etc/sudoers.d/runner \
 && (grep -qE '^[@#]includedir /etc/sudoers.d' /etc/sudoers || echo '@includedir /etc/sudoers.d' >> /etc/sudoers) \
 && visudo -c \
 && runuser -u runner -- sudo -n true
USER runner
WORKDIR /home/runner

# The Redis variant (target `redis`): the base plus a pinned redis-server and ci-redis, for jobs that
# need Redis without Postgres. (The pg target takes REDIS_VERSION to have both.)
FROM base AS redis
USER root
ARG REDIS_VERSION=6:8.10.2-1rl1~noble1
# sha256 of redis.asc, a copy of https://packages.redis.io/keys/deb (Redis signing key)
ARG REDIS_KEY_SHA256=55a8b326eaac745c3fdf3e3be75d3dde0190464efa02a66e192abefbd545accf
COPY install-redis.sh redis.asc ci-redis /tmp/redis/
RUN bash /tmp/redis/install-redis.sh \
 && install -m 0755 /tmp/redis/ci-redis /usr/local/bin/ci-redis \
 && rm -rf /tmp/redis
USER runner
WORKDIR /home/runner

# The PHP variant (target `php`): the base plus PHP 8.3, 8.4 and 8.5 from the ondrej/php PPA and Composer, for
# PHP projects. shivammathur/setup-php cannot run on the default images: it calls `sudo` for every
# step (apt, ln, tee), which the runner user does not have, and it then waits instead of failing
# (#38). So PHP is baked in and a job picks a version with `use-php <version>` (first on PATH for
# the later steps, no root), with no setup-php step. Without it, `php` is the newest installed.
FROM base AS php
USER root

# Space-separated PHP versions and the extensions installed for each (php<ver>-<ext> packages).
ARG PHP_VERSIONS="8.3 8.4 8.5"
ARG PHP_EXTENSIONS="cli mbstring zip curl xml sqlite3 intl bcmath"
# Fingerprint of the ondrej/php PPA signing key, fetched from the Ubuntu keyserver and checked by
# gpg against it
ARG PPA_FPR=B8DC7E53946656EFBCE4C1DD71DAEAAB4AD4CAB6
ARG COMPOSER_VERSION=2.10.3
ARG COMPOSER_SHA256=7a2d379d5b8ffdaa028580ef26494c36d2feef4b178d3dd1473a4dbc5e17c8d6

RUN apt-get update \
 && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends gnupg \
 && gpg --batch --keyserver hkps://keyserver.ubuntu.com --recv-keys "${PPA_FPR}" \
 && gpg --batch --export "${PPA_FPR}" > /usr/share/keyrings/ondrej-php.gpg \
 && echo "deb [signed-by=/usr/share/keyrings/ondrej-php.gpg] https://ppa.launchpadcontent.net/ondrej/php/ubuntu noble main" \
      > /etc/apt/sources.list.d/ondrej-php.list \
 && apt-get update \
 && for v in ${PHP_VERSIONS}; do \
      pkgs=""; for e in ${PHP_EXTENSIONS}; do pkgs="${pkgs} php${v}-${e}"; done; \
      DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends ${pkgs}; \
    done \
 && rm -rf /var/lib/apt/lists/*

# Composer, from the release at getcomposer.org pinned by version and sha256 (the value is
# https://getcomposer.org/download/<version>/composer.phar.sha256sum; the build fails if it differs).
RUN test -n "${COMPOSER_SHA256}" \
 && curl -fsSL -o /usr/local/bin/composer "https://getcomposer.org/download/${COMPOSER_VERSION}/composer.phar" \
 && echo "${COMPOSER_SHA256}  /usr/local/bin/composer" | sha256sum -c - \
 && chmod 0755 /usr/local/bin/composer

# use-php <version>: first on PATH for the following steps of the job, with no root. php, phpize and
# friends resolve to that version through a shim directory in the job's temp dir.
COPY use-php /usr/local/bin/use-php
RUN chmod 0755 /usr/local/bin/use-php \
 && for v in ${PHP_VERSIONS}; do php"${v}" -v >/dev/null; done

USER runner
WORKDIR /home/runner

# The default target stays the plain runner image.
FROM base

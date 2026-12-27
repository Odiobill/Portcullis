# Backup sidecar — PostgreSQL 18 clients + the Portcullis backup scripts.
#
# The base image is pinned to postgres:18-alpine so pg_dump/pg_restore/psql
# always match the PostgreSQL 18 registry server (pg_dump refuses to dump a
# server newer than its own major version). The postgres Alpine image already
# provides bash, flock, an /etc/localtime timezone database and the versioned
# clients; no unversioned postgresql-client is installed.
FROM postgres:18-alpine

# Set timezone for the daily schedule (kept explicit; BACKUP_TZ can override
# it at run time).
ENV TZ=Europe/Rome

WORKDIR /app

COPY backup.sh retention.sh entrypoint.sh lib.sh ./
RUN chmod +x backup.sh retention.sh entrypoint.sh && \
    bash -n backup.sh retention.sh entrypoint.sh lib.sh && \
    pg_dump --version && pg_restore --version && psql --version

VOLUME ["/backups"]

ENTRYPOINT ["/bin/bash", "./entrypoint.sh"]

ARG PORTCULLIS_BUILD_VERSION=dev
ARG PORTCULLIS_BUILD_REVISION=unknown
LABEL org.opencontainers.image.version="$PORTCULLIS_BUILD_VERSION" \
      org.opencontainers.image.revision="$PORTCULLIS_BUILD_REVISION"

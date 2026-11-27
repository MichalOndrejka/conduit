# Versions and upgrading

Each release is published as `michalondrejka/conduit:X.Y.Z` (also `:X.Y` and
`:latest`) and a matching compose file,
`michalondrejka/conduit-compose:X.Y.Z`, that runs exactly that image. What
changed in each release, and anything to do when upgrading to it, is in the
[changelog](../../CHANGELOG.md) and on the
[releases page](https://github.com/MichalOndrejka/conduit/releases).

The running version is shown at the bottom of the sidebar, in `/health`, and
by `docker exec conduit /conduit version`.

## Pin a version

`latest` moves to every new release. To stay on one, use its version instead:

```
docker compose -f oci://docker.io/michalondrejka/conduit-compose:1.2.0 up -d
```

Standalone: run `michalondrejka/conduit:1.2.0` instead of `:latest`.

## Before upgrading

1. Read the **Upgrade notes** of every release between yours and the new one
   in the [changelog](../../CHANGELOG.md). They say when sources re-sync or
   re-embed, and when an MCP tool was renamed or removed.
2. Back up the data volume (sources, credentials, settings). Stop Conduit first:

   ```
   docker compose -p conduit stop conduit
   docker run --rm -v conduit_conduit_data:/data -v "${PWD}:/backup" busybox tar czf /backup/conduit-data.tgz -C /data .
   ```

   Standalone: the volume is `conduit_data`. The Qdrant volume holds only the
   index, which a sync rebuilds; back it up the same way to skip re-embedding.

## Upgrade

Compose, to the latest release:

```
docker compose -f oci://docker.io/michalondrejka/conduit-compose:latest pull
docker compose -f oci://docker.io/michalondrejka/conduit-compose:latest up -d
```

Or to a given release, with its version in place of `latest`. Standalone: see
[Update](standalone.md#update).

## Downgrading

Not supported: a newer version may convert the data folder in ways an older
one can't read. To go back, restore the backup taken before upgrading:

```
docker compose -p conduit stop conduit
docker run --rm -v conduit_conduit_data:/data -v "${PWD}:/backup" busybox sh -c "rm -rf /data/* /data/.[!.]* ; tar xzf /backup/conduit-data.tgz -C /data"
```

Then start the older version's compose file.

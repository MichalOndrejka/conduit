# Install as a standalone container

Runs Conduit and Qdrant with plain `docker run`, against Ollama installed on
the host. Use it when Compose isn't available; otherwise
[Docker](docker.md) does the same with one command.

## Prerequisites

- [Docker Desktop](https://docs.docker.com/get-docker/)
- [Ollama](https://ollama.com/download)
- 8 GB memory, 10 GB disk
- Windows: [WSL 2](https://learn.microsoft.com/windows/wsl/install) (`wsl --install`)
- Linux: start Ollama with `OLLAMA_HOST=0.0.0.0` so containers can reach it

## Install

```
ollama pull nomic-embed-text-v2-moe
docker network create conduit
docker run -d --name qdrant --network conduit --restart unless-stopped -v qdrant_data:/qdrant/storage qdrant/qdrant:v1.13.6
```

PowerShell:

```powershell
docker run -d --name conduit --network conduit --restart unless-stopped `
  -p 127.0.0.1:8000:8000 -v conduit_data:/data `
  --add-host=host.docker.internal:host-gateway `
  -e QDRANT_URL=http://qdrant:6333 `
  michalondrejka/conduit:latest
```

bash:

```bash
docker run -d --name conduit --network conduit --restart unless-stopped \
  -p 127.0.0.1:8000:8000 -v conduit_data:/data \
  --add-host=host.docker.internal:host-gateway \
  -e QDRANT_URL=http://qdrant:6333 \
  michalondrejka/conduit:latest
```

Open http://localhost:8000. Ollama's URL and models are on the Settings page.

## Stop

```
docker stop conduit qdrant
```

## Update

Back up first and read the upgrade notes: [Versions and upgrading](upgrading.md).

```
docker pull michalondrejka/conduit:latest
docker rm -f conduit
```

Then run the `docker run -d --name conduit …` command again. Data stays in the
`conduit_data` volume.

Proxy, models: [Customization](../customization.md).

# Where Is - Family Location Tracker

A self-hosted Go service that receives location updates from Home Assistant,
OwnTracks, and Traccar, stores them in SQLite, and displays everyone's latest
location on a live map. An authenticated admin interface lets you manage people,
device credentials, and integration endpoints.

## Features

- **Live map**: Public landing page showing the latest location of every tracked
  person. Updates in real time via Server-Sent Events.
- **Privacy controls**: public coordinates can be obfuscated, people can be hidden
  from the public map while still accepting updates, and the whole map can be
  locked behind admin login.
- **Multiple ingestion protocols**:
  - **OwnTracks** HTTP JSON location reports (`/api/v1/owntracks`)
  - **Traccar** OSMAND-style GET/POST parameters (`/api/v1/traccar`)
  - **Home Assistant webhook** JSON (`/api/v1/webhook/{personID}?token=...`)
- **Credential-based access**: each device or integration gets its own token
  scoped to a single person. Raw tokens are shown only once and stored only as
  SHA-256 hashes.
- **Authenticated admin backend**: bcrypt-hashed admin passwords, HttpOnly
  session cookies, CSRF protection, and brute-force tarpit on login.
- **Admin tools**: manage people, device credentials, and admins; view per-device
  locations; browse per-person location history.
- **Home Assistant export**: a token-protected `GET /api/ha/people` feed lets HA
  pull everyone back onto its own map as native device trackers for automations
  (no MQTT or custom integration required).
- **Dark mode**: toggle on both the public map and admin panel.
- **Health endpoint**: `GET /healthz` for reverse-proxy and systemd health checks.
- **SQLite storage** with WAL mode, automatic schema migrations, and configurable
  location-history retention.

## Quick start

```bash
# Build
go build -o whereis ./cmd/whereis

# Run (on first boot a random admin password is printed to stdout)
./whereis

# Or with an explicit config file
./whereis -config config.yaml

# Print version
./whereis -version
```

If `config.yaml` or `config.yml` exists in the working directory, it is loaded automatically without needing `-config`.

### Reset admin password

If you lose the generated admin password, reset it without starting the server:

```bash
# Generate a new random password
./whereis -reset-admin-password

# Set a specific password
./whereis -reset-admin-password -admin-username admin -admin-password "your-new-password"
```

On first start the service creates an `admin` user with a random 24-character
password and prints the credentials to stdout. Save that password, then open
http://localhost:8080 for the map and http://localhost:8080/admin for the admin
panel.

## Configuration

Configuration precedence (highest first):
1. Command-line flags
2. Environment variables
3. Config file
4. Defaults

| Environment variable      | Flag               | Default      | Description                          |
|---------------------------|--------------------|--------------|--------------------------------------|
| `WHEREIS_CONFIG`          | `-config`          | (none)       | Path to YAML config file             |
| `WHEREIS_ADDR`            | `-addr`            | `127.0.0.1:8080` | HTTP listen address              |
| `WHEREIS_DB`              | `-db`              | `whereis.db` | SQLite database path                 |
| `WHEREIS_SESSION_SECRET`  | `-session-secret`  | generated    | Session cookie signing secret        |
| `WHEREIS_SECURE_COOKIES`  | `-secure-cookies`  | `false`      | Set `Secure` flag on session cookies |
| `WHEREIS_SITE_TITLE`      | (n/a)              | `Where Is`   | Public service name shown in the UI  |
| `WHEREIS_STALE_TIMEOUT`   | (n/a)              | `30m`        | Ignore locations older than this     |
| `WHEREIS_OBFUSCATE_PUBLIC_LOCATIONS` | (n/a)   | `true`       | Round public map coordinates         |
| `WHEREIS_PUBLIC_LOCATION_PRECISION`  | (n/a)   | `3`          | Decimal places for public coords     |
| `WHEREIS_PUBLIC_MAP_REQUIRES_AUTH`   | (n/a)   | `false`      | Require login to view map            |
| `WHEREIS_LOCATION_HISTORY_RETENTION` | (n/a)   | `2160h`      | How long to keep location history    |
| `WHEREIS_TRUSTED_PROXY`              | `-trusted-proxy` | (none) | Comma-separated trusted proxy CIDRs  |
| `WHEREIS_REQUEST_BIN_ENABLED`        | `-request-bin`   | `false`| Enable unauthenticated request bin   |
| `WHEREIS_HA_READ_TOKEN`              | (n/a)              | (none)       | Bearer token for HA `GET /api/ha/people` |
| `WHEREIS_UPDATE_ENABLED`             | (n/a)              | `false`      | Enable self-update (UI card + CLI)       |

See `config.example.yaml` for a complete config file template.

## Systemd install

Run as a dedicated user with a systemd service:

```bash
# Create user and data directory
sudo useradd -r -s /usr/sbin/nologin -d /var/lib/whereis -m whereis

# Build and install binary
sudo cp whereis /usr/local/bin/whereis
sudo chmod +x /usr/local/bin/whereis

# Install config and service files
sudo cp config.example.yaml /var/lib/whereis/config.yaml
sudo cp whereis.service /etc/systemd/system/whereis.service

# Set ownership
sudo chown -R whereis:whereis /var/lib/whereis

# Edit /var/lib/whereis/config.yaml, then start the service
sudo systemctl daemon-reload
sudo systemctl enable --now whereis
sudo systemctl status whereis
```

The service writes stdout/stderr to `/var/log/whereis/stdout.log` and
`/var/log/whereis/stderr.log` (`LogsDirectory=` creates and owns that
 directory for the `whereis` user). Check the logs for the generated admin
password:

```bash
sudo tail -f /var/log/whereis/stderr.log
# or, if you prefer journald:
sudo journalctl -u whereis -n 50
```

## Docker

Pre-built multi-architecture images are published to GHCR on every release:

```bash
docker pull ghcr.io/matthewgall/whereis:latest
docker run -d -p 8080:8080 -v $(pwd)/data:/data \
  -e WHEREIS_SESSION_SECRET=$(openssl rand -hex 32) \
  ghcr.io/matthewgall/whereis
```

Available architectures: `amd64`, `arm64`, `armv6`, `armv7`, `ppc64le`, `riscv64`,
`s390x` (single manifest per tag — Docker picks yours automatically).

To build locally instead:

```bash
docker build -t whereis .
docker run -d -p 8080:8080 -v $(pwd)/data:/data \
  -e WHEREIS_SESSION_SECRET=$(openssl rand -hex 32) \
  whereis
```

Check the container logs on first run to retrieve the generated admin password.

To use a config file, mount it into the container and pass `-config`:

```bash
docker run -d -p 8080:8080 -v $(pwd)/data:/data -v $(pwd)/config.yaml:/app/config.yaml \
  -e WHEREIS_SESSION_SECRET=$(openssl rand -hex 32) \
  whereis -config /app/config.yaml
```

## Setting up integrations

1. Log in to `/admin`.
2. Add a **Person** (e.g., "Mom").
3. Create a **Device Credential** for that person and copy the token.
4. Configure your app:

### OwnTracks

Set the HTTP endpoint to:

```
https://your-domain.example.com/api/v1/owntracks
```

And add the header:

```
Authorization: Bearer wf_xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx
```

### Traccar

The endpoint accepts two formats.

#### OSMAND-style parameters

Use the URL:

```
https://your-domain.example.com/api/v1/traccar?lat={latitude}&lon={longitude}&batt={batteryLevel}
```

Authenticate with one of:

- `Authorization: Bearer wf_xxx...`
- `?token=wf_xxx...` query parameter

#### JSON device-id format

Some Traccar clients (and the Transistor Software background-geolocation plugin)
send a JSON POST body with a `device_id` field and no auth token. To support
that, create a Traccar credential and enter the client `device_id` in the
**Device ID** field. The client then POSTs to:

```
https://your-domain.example.com/api/v1/traccar
```

with a body like:

```json
{
  "device_id": "51023984",
  "location": {
    "timestamp": "2026-07-03T17:48:56.203Z",
    "coords": {
      "latitude": 51.5121417,
      "longitude": -3.6014053,
      "accuracy": 17.59,
      "altitude": 120.8
    },
    "battery": { "level": 0.93, "is_charging": true }
  }
}
```

### Home Assistant

The Home Assistant integration uses a `rest_command` that posts to the webhook endpoint. The URL contains the numeric `person_id` from the admin panel and a device credential token.

#### 1. Define a `rest_command`

Add to `configuration.yaml` (replace `PERSON_ID` and `TOKEN`):

```yaml
rest_command:
  whereis_alice:
    url: "https://your-domain.example.com/api/v1/webhook/PERSON_ID?token=TOKEN"
    method: POST
    headers:
      Content-Type: application/json
    payload: >
      {
        "latitude": {{ state_attr("person.alice", "latitude") | float }},
        "longitude": {{ state_attr("person.alice", "longitude") | float }},
        "gps_accuracy": {{ state_attr("person.alice", "gps_accuracy") | int(default=0) }},
        "battery": {{ state_attr("person.alice", "battery_level") | int(default=0) }}
      }
```

If your `person` entity does not expose `battery_level`, you can use the companion app's `sensor.alice_battery_level` instead:

```yaml
        "battery": {{ states("sensor.alice_battery_level") | int(default=0) }}
```

#### 2. Trigger on zone enter / leave

This automation updates the map only when Alice enters or leaves a specific zone:

```yaml
automation:
  - alias: "Where Is - Alice zone change"
    trigger:
      - platform: zone
        entity_id: person.alice
        zone: zone.home
        event: enter
      - platform: zone
        entity_id: person.alice
        zone: zone.home
        event: leave
    action:
      - service: rest_command.whereis_alice
```

Repeat the trigger block for other zones you care about (work, school, etc.).

#### 3. Trigger on every location update (recommended)

If you want near real-time tracking, trigger on any state change of the `person` entity instead of only zone transitions:

```yaml
automation:
  - alias: "Where Is - Alice location update"
    trigger:
      - platform: state
        entity_id: person.alice
    condition:
      - condition: template
        value_template: "{{ state_attr('person.alice', 'latitude') is not none }}"
    action:
      - service: rest_command.whereis_alice
```

This fires whenever Home Assistant receives a location update from the mobile app.

#### 4. Sending updates for everyone

Create one `rest_command` per person and one automation per person, or use a single automation with `choose` / `repeat` if you prefer.

### Exposing people back to Home Assistant (pull)

whereis can also be a *source* for Home Assistant so your family appears on the
HA map and you can build automations on top of them. HA reads a JSON endpoint
via a REST sensor, and template `device_tracker` entities turn each person into
a native map marker with full presence semantics (home / not_home / zones). This
needs no MQTT and no custom integration.

**1. Set a read token.** Generate one and add it to your config (or set
`WHEREIS_HA_READ_TOKEN`):

```bash
openssl rand -hex 32
```

```yaml
# config.yaml
ha_read_token: "paste-the-token-here"
```

**2. Add the REST sensor** to Home Assistant (`configuration.yaml`):

```yaml
rest:
  - resource: "https://your-domain.example.com/api/ha/people"
    headers:
      Authorization: "Bearer paste-the-token-here"
    scan_interval: 30
    sensor:
      - name: "Where Is people feed"
        value_template: "{{ value_json.count }}"
        json_attributes:
          - people
          - updated
```

This creates `sensor.where_is_people_feed` whose `people` attribute is a list of
`{ name, slug, has_location, latitude, longitude, accuracy, battery, ... }`.

**3. Turn people into device trackers** (these show on the HA map and are
automatable). Add one block per person, keyed by the `slug` returned by the
endpoint (lowercased name with non-alphanumerics as underscores):

```yaml
template:
  - device_tracker:
      - name: "Alice"
        unique_id: whereis_alice
        icon: mdi:account
        latitude: >
          {% set p = state_attr('sensor.where_is_people_feed', 'people')
                    | selectattr('slug', 'eq', 'alice_smith') | first %}
          {{ p.latitude if p and p.has_location else none }}
        longitude: >
          {% set p = state_attr('sensor.where_is_people_feed', 'people')
                    | selectattr('slug', 'eq', 'alice_smith') | first %}
          {{ p.longitude if p and p.has_location else none }}
        attributes:
          battery: >
            {% set p = state_attr('sensor.where_is_people_feed', 'people')
                      | selectattr('slug', 'eq', 'alice_smith') | first %}
            {{ p.battery if p and p.has_location else none }}
```

After a restart (or a template reload), `device_tracker.alice` appears on the
HA map and can be used in automations like any other tracker — for example as a
`zone` trigger or in `device_tracker` state conditions.

Notes:

- Coordinates from `/api/ha/people` are always **full precision**; public map
  obfuscation does not apply to this endpoint.
- The token reader sees **every** person, including ones hidden from the public
  map, since Home Assistant is a trusted private consumer.
- If `ha_read_token` is unset, the endpoint only responds to logged-in admin
  sessions (handy for a quick browser check at `/api/ha/people`).

## Request bin (for exploring new clients)

Enable the request bin by setting `request_bin_enabled: true` in the config or
using the `-request-bin` flag. When enabled, any HTTP request to
`/api/v1/bin/*` is captured (method, path, query, headers, body, remote
address) and stored in the database. The endpoint returns `{"ok": true}`.

This is useful when you have a new GPS client and aren't sure what format or
auth it uses. Point it at:

```
https://your-domain.example.com/api/v1/bin/anything
```

Then check the captured requests in `/admin` under **Request Bin**.

**Warning:** the request bin is unauthenticated. Only enable it temporarily and
behind a reverse proxy or firewall.

## Security notes

- Always set `WHEREIS_SESSION_SECRET` so sessions survive restarts.
- Run behind a reverse proxy (Caddy, nginx, Traefik) that terminates TLS.
- Once TLS is in place, set `WHEREIS_SECURE_COOKIES=true` so session cookies
  are only sent over HTTPS.
- The public map endpoint is intentionally unauthenticated. Keep the service
  behind your firewall or protect it at the reverse-proxy layer if you do not
  want the map to be public.

## Releases

Releases are automated with [GoReleaser](https://goreleaser.com) via the
`Release` workflow. Publish a new version by tagging:

```bash
git tag -a v0.1.0 -m "v0.1.0"
git push origin v0.1.0
```

The workflow then builds and attaches to the GitHub release:

- **Binaries** for Linux (386, amd64, armv5–v7, arm64, loong64, ppc64le,
  riscv64, s390x), macOS (Intel + Apple Silicon), Windows (386, amd64, arm64),
  FreeBSD, OpenBSD, NetBSD and Illumos — compressed archives with checksums.
- **Packages** (`.deb`, `.rpm`, `.apk`) bundling the binary, the systemd unit
  and an example config; the post-install script creates the `whereis` user and
  data directory.
- **Multi-arch Docker images** pushed to `ghcr.io/matthewgall/whereis` via
  Buildx + QEMU, tagged `{{version}}` and `latest`.

Version metadata (`whereis -version`) is injected at build time from the tag.

Test a release locally without publishing anything:

```bash
goreleaser release --snapshot --skip=publish --clean
```

## Self-updating

whereis can update itself from GitHub releases. Enable it with
`update_enabled: true` (config/env) to get an **Updates** card in the admin
panel, or use the CLI flags which work regardless of config:

```bash
whereis -check-update   # compare installed version against the latest release
whereis -update         # download, verify and install the latest release
sudo systemctl restart whereis
```

How it stays safe:

- The archive for your exact platform is downloaded over HTTPS and its SHA-256
  is verified against the release's `checksums.txt` before anything touches
  disk.
- The new binary is written next to the old one and swapped in with atomic
  renames; the previous binary is kept as `<binary>.bak` for rollback.
- The process never restarts itself — apply, then restart on your terms.

Notes:

- Under the systemd install, the service user can't write to
  `/usr/local/bin` (by design). Use `sudo whereis -update` there; the admin UI
  works best for setups where the binary directory is writable by the service
  user (or run the check in the UI and apply via CLI).
- Docker users should keep pulling new images instead — replacing a binary
  inside a container won't survive `docker pull`.
- Set `WHEREIS_GITHUB_TOKEN` to avoid GitHub's unauthenticated API rate limit
  (60 requests/hour) if your instance checks often.

## Development

Requires Go 1.26 or newer.

```bash
go test ./...
go vet ./...
go build -o whereis ./cmd/whereis
```

## License

MIT

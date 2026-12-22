# Azulejo

A small, self-hosted **app portal**: a tile dashboard for the applications you run at home.
One Docker container, no separate web server, no database server.

*Azulejo* is the Portuguese word for the painted ceramic tiles you see on walls in Lisbon and Porto.

## Features

- **Tiles** with logo, name, description, category and accent color. Responsive grid for desktop and phone.
- **Display settings** in the header, saved per browser and usable without login:
  - colors: automatic (follows the system, including its contrast setting), light, dark or high contrast;
  - size: normal, large or extra large;
  - view: tiles, or a compact list with foldable sections (favorites, shared, own).
- **Accessibility**: everything works with the keyboard, including sorting, and is labelled for screen readers. Respects the system settings for reduced motion and forced colors.
- **Shared tiles** maintained by admins, visible to everyone, to all logged-in users, or only to selected **groups**.
- **Personal tiles**: every logged-in user can add their own.
- **Favorites**: logged-in users star tiles; favorites appear at the top in their own order (drag or use the arrow buttons in edit mode).
- **Internal and external address per tile.** Azulejo detects whether you are at home or outside:
  - at home it opens the preferred address, the other one stays one click away;
  - from outside the internal link is shown as inactive, a tile with only an internal address is greyed out;
  - the detection can be switched manually in the header (handy on VPN).
- **Logos**: search the [dashboard-icons](https://github.com/homarr-labs/dashboard-icons) collection, upload your own, or fetch the favicon from the app. Logos are stored locally.
- **Login**: local users (bcrypt) and **SSO via OpenID Connect / OAuth2**, tested against EGroupware. Groups and the admin role can come from the SSO provider.
- **Single static binary**, SQLite (pure Go) on a volume, multi-arch image for `amd64` and `arm64` (Raspberry Pi 4).

## Quick start

```yaml
services:
  azulejo:
    image: ghcr.io/svenpaush/azulejo:latest
    restart: unless-stopped
    ports: ["8080:8080"]
    volumes: ["azulejo-data:/data"]
    environment:
      AZULEJO_ADMIN_PASSWORD: "change-me-please"
volumes:
  azulejo-data:
```

`docker compose up -d`, open `http://<host>:8080` and log in as `admin`.
If you do not set `AZULEJO_ADMIN_PASSWORD`, a random password is printed once to the container log (`docker logs azulejo`).

### Forgot the admin password?

Either run, while the container is up:

```sh
docker exec azulejo /azulejo -reset-admin
```

It prints a new random password for `AZULEJO_ADMIN_USER` (set `AZULEJO_RESET_PASSWORD` in the exec to choose one: `docker exec -e AZULEJO_RESET_PASSWORD=... azulejo /azulejo -reset-admin`).

Or set `AZULEJO_RESET_ADMIN=true` and restart: the admin gets `AZULEJO_ADMIN_PASSWORD` (or a random one, printed to the log). **Remove the variable afterwards**, otherwise every restart resets the password again.

Both ways make the account an unlocked local admin again (it is re-created if it was deleted) and log out its sessions. Nothing else is changed.

The container runs as user `65532`. With a bind mount instead of a named volume, run `chown -R 65532:65532 ./data` first.

## Configuration

| Variable | Default | Meaning |
|---|---|---|
| `AZULEJO_TITLE` | `Azulejo` | Page title |
| `AZULEJO_BASE_URL` | | Public URL, e.g. `https://portal.example.org`. Needed for SSO. |
| `AZULEJO_ADMIN_USER` | `admin` | Initial admin, created only when the database is empty |
| `AZULEJO_ADMIN_PASSWORD` | random | Password of the initial admin |
| `AZULEJO_RESET_ADMIN` | `false` | `true` resets the initial admin on every start, see above |
| `AZULEJO_SESSION_DAYS` | `30` | Login lifetime |
| `AZULEJO_INTERNAL_NETWORKS` | private ranges | Client networks that count as "home" (comma separated CIDRs) |
| `AZULEJO_TRUSTED_PROXIES` | private ranges | Peers allowed to set `X-Forwarded-For` / `X-Forwarded-Proto` |
| `AZULEJO_INTERNAL_HOSTS` | | Optional: host names that always mean "home" (`*.lan` allowed) |
| `AZULEJO_EXTERNAL_HOSTS` | | Optional: host names that always mean "outside" |
| `AZULEJO_LISTEN` | `:8080` | Listen address |
| `AZULEJO_DATA` | `/data` | Data directory (database and logos) |

### Home or outside: how detection works

Azulejo looks at the real client IP. Behind a reverse proxy it reads `X-Forwarded-For`, but **only when the request comes from a trusted proxy**, and walks the header from right to left so a client cannot fake an internal address.
If the client IP is in `AZULEJO_INTERNAL_NETWORKS`, you are at home.

**Nginx Proxy Manager** sends `X-Forwarded-For` by default. With NPM running in Docker on the same host, the defaults work. To be strict, set `AZULEJO_TRUSTED_PROXIES` to the NPM container's or host's IP and `AZULEJO_INTERNAL_NETWORKS` to your LAN, e.g. `192.168.178.0/24`.

The current result and your IP are shown in the page footer and in the tooltip of the network badge.

### SSO with EGroupware

1. In EGroupware: *Admin → Applications → OpenID / OAuth2 server → Clients → Add*.
   - Redirect URI: `https://portal.example.org/auth/oidc/callback`
   - Grant: *Authorization Code*, scopes `openid profile email`
2. Set in Azulejo:
   ```
   AZULEJO_BASE_URL=https://portal.example.org
   OIDC_EGROUPWARE_URL=https://egw.example.org/egroupware
   OIDC_CLIENT_ID=azulejo
   OIDC_CLIENT_SECRET=...
   ```
   EGroupware has no discovery document, so Azulejo fills in its fixed endpoints
   (`/openid/endpoint.php/authorize`, `/access_token`, `/userinfo`).

### SSO with any other OpenID Connect provider

Authentik, Authelia, Keycloak, Zitadel, …: set `OIDC_ISSUER` (discovery URL without `/.well-known/...`), `OIDC_CLIENT_ID`, `OIDC_CLIENT_SECRET`. The ID token is verified.

| Variable | Default | Meaning |
|---|---|---|
| `OIDC_NAME` | `EGroupware` | Label of the login button |
| `OIDC_ISSUER` | | Issuer for discovery mode |
| `OIDC_EGROUPWARE_URL` | | EGroupware base URL (manual endpoints) |
| `OIDC_AUTH_URL`, `OIDC_TOKEN_URL`, `OIDC_USERINFO_URL` | | Manual endpoints for other OAuth2 servers |
| `OIDC_CLIENT_ID`, `OIDC_CLIENT_SECRET` | | Client credentials |
| `OIDC_REDIRECT_URL` | `BASE_URL/auth/oidc/callback` | Override the callback |
| `OIDC_SCOPES` | `openid,profile,email` | Requested scopes |
| `OIDC_USERNAME_CLAIM` | `preferred_username` | Falls back to `email`, then `sub` |
| `OIDC_GROUPS_CLAIM` | `groups` | Claim with group names. Groups are created in Azulejo automatically and the user's memberships are replaced by them on every login. |
| `OIDC_ADMIN_GROUP` | | Members of this group become admins (and others lose admin on SSO login) |
| `OIDC_AUTO_CREATE` | `true` | Create unknown users on first SSO login |

An SSO login is linked to an existing local account with the same user name, so you can create users first and let them sign in with SSO later. The local admin keeps working when the SSO server is down.

## Development

```sh
go run .            # AZULEJO_DATA=./data go run .
go test ./...
```

The frontend is plain HTML, CSS and JavaScript in `web/`, embedded into the binary. No build step.

Images are built by GitHub Actions (`.github/workflows/docker.yml`) for `linux/amd64` and `linux/arm64` and pushed to `ghcr.io` on every push to `main` and for tags `v*`.

## License

Azulejo is free software under the [GNU General Public License v3.0](LICENSE).
All Go dependencies use GPL-compatible licenses (BSD, MIT, Apache-2.0).

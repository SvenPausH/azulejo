<p align="center">
  <img src="web/logo.svg" width="128" height="128" alt="Azulejo logo">
</p>

<h1 align="center">Azulejo</h1>

A small, self-hosted **app portal**: a tile dashboard for the applications you run at home.
One Docker container or [a single program](#without-docker), no separate web server, no database server.

*Azulejo* is the Portuguese word for the painted ceramic tiles you see on walls in Lisbon and Porto.

![Tile view with favorites and categories](docs/screenshots/tiles.png)

<p>
  <img src="docs/screenshots/phone-tiles.png" width="32%" alt="Phone, away from home: internal links are inactive, tiles with only an internal address are greyed out">
  <img src="docs/screenshots/phone-list.png" width="32%" alt="Phone, list view">
</p>

More pictures: [display settings](#display-and-accessibility), [tile editor](#tiles). The user interface is in German.

## Features

- **Tiles** with logo, name, description, category and accent color. Responsive grid for desktop and phone.
- **Display settings** in the header, saved per browser and usable without login:
  - colors: automatic (follows the system, including its contrast setting), light, dark or high contrast;
  - size: normal, large or extra large;
  - view: tiles, or a compact list with foldable sections (favorites, shared, own).
- **Accessibility**: everything works with the keyboard, including sorting, and is labelled for screen readers. Respects the system settings for reduced motion and forced colors.
- **Shared tiles** maintained by admins, visible to everyone, to all logged-in users, or only to selected **groups**.
- **Administration** with search, filters and sortable columns for users, groups and shared tiles.
- **Personal tiles**: every logged-in user can add their own.
- **Favorites**: logged-in users star tiles; favorites appear at the top in their own order (drag or use the arrow buttons in edit mode).
- **Internal and external address per tile.** Azulejo detects whether you are at home or outside:
  - at home it opens the preferred address, the other one stays one click away;
  - from outside the internal link is shown as inactive, a tile with only an internal address is greyed out;
  - the detection can be switched manually in the header (handy on VPN).
- **Logos**: search the [dashboard-icons](https://github.com/homarr-labs/dashboard-icons) collection, upload your own, or fetch the favicon from the app. Logos are stored locally.
- **Login**: local users (bcrypt) and **SSO via OpenID Connect / OAuth2**, tested against EGroupware. Groups and the admin role can come from the SSO provider.
- **Backup and restore**: scheduled, checked and optionally encrypted backups, copied to your backup server over SSH, with retention rules. Restore in the browser from a local backup, from the server or from a file.
- **Single static binary**, SQLite (pure Go) on a volume, multi-arch image for `amd64` and `arm64` (Raspberry Pi 4).
- **Low resource usage**: about 20 MB of RAM, measured in everyday use on a Raspberry Pi 4. The image is a download of about 6 MB.

## What is different?

There are already many good dashboards. [Homarr](https://homarr.dev), [homepage](https://gethomepage.dev), [Dashy](https://dashy.to) and [Glance](https://github.com/glanceapp/glance) can show live data from your services in widgets. Azulejo deliberately does not. It is a **portal**: a small start page that takes several people, at home or on the road, to the right application.

- **Small on purpose.** One binary and one SQLite file in one container, about 20 MB of RAM on a Raspberry Pi 4. No widgets, no status checks, no integrations to maintain.
- **Two addresses per tile.** Each tile can have an internal and a public link. Azulejo detects, also behind a reverse proxy, whether you are at home or outside, and makes internal links inactive when they would not work.
- **Shared and personal.** Admins maintain tiles for everyone or for selected groups, and every user can add their own tiles and favorites. Admin is a role, not a single account: any number of users can have it, also through a group from your SSO provider.
- **Everything in the browser.** Tiles, users and groups are managed in the user interface, not in YAML files. Local accounts and SSO work side by side.
- **No lockout.** If you lose the admin password, [one command](#forgot-the-admin-password) restores access.
- **Backups included.** Azulejo backs itself up every day, on request encrypted and copied to another machine over SSH, and restores in the browser. See [Backup and restore](#backup-and-restore).
- **Accessibility matters.** Keyboard operation, screen reader labels, high contrast, larger tiles and a list view are built in, see [Display and accessibility](#display-and-accessibility).

Some of this exists elsewhere too. Homarr, for example, also has users, groups and SSO. If you want widgets, integrations or live status, one of the projects above is the better choice.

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

### Without Docker

Every [release](https://github.com/SvenPausH/azulejo/releases) has the finished program for Linux on `arm64` (Raspberry Pi with a 64-bit system) and `amd64` (PC, server). It needs nothing else installed. [Azulejo without Docker](docs/linux-service.md) shows how to set it up as a systemd service, update it, and move an existing installation out of Docker.

### Forgot the admin password?

Without Docker, see [the commands there](docs/linux-service.md#command-line). With Docker, either run, while the container is up:

```sh
docker exec azulejo /azulejo -reset-admin
```

It prints a new random password for `AZULEJO_ADMIN_USER` (set `AZULEJO_RESET_PASSWORD` in the exec to choose one: `docker exec -e AZULEJO_RESET_PASSWORD=... azulejo /azulejo -reset-admin`).

Or set `AZULEJO_RESET_ADMIN=true` and restart: the admin gets `AZULEJO_ADMIN_PASSWORD` (or a random one, printed to the log). **Remove the variable afterwards**, otherwise every restart resets the password again.

Both ways make the account an unlocked local admin again (it is re-created if it was deleted) and log out its sessions. Nothing else is changed.

The container runs as user `65532`. With a bind mount instead of a named volume, run `chown -R 65532:65532 ./data` first.

## Usage

### Tiles

After login, open the menu behind your name: *Kachel hinzufügen* adds a tile, *Bearbeiten* starts the edit mode. There, click a tile to change it, and sort by dragging or with the arrow buttons. Admins decide in the same editor whether a tile is shared and who can see it.

![Tile editor](docs/screenshots/editor.png)

### Display and accessibility

The *Darstellung* button in the header opens the display settings. They are stored in the browser, so they also work without login and can differ per device.

| Setting | Choices |
|---|---|
| Colors (*Farben*) | *Automatisch* follows the system: light or dark, and high contrast if the system asks for more contrast. *Hell* (light), *Dunkel* (dark). *Starker Kontrast* (high contrast): black on white or white on black, depending on whether the system is light or dark. |
| Size (*Größe*) | *Normal*, *Groß* (large), *Sehr groß* (extra large). Text and logos grow with the tiles. |
| View (*Ansicht*) | *Kacheln* (tiles) or *Liste* (list) with foldable sections. |

![Display settings](docs/screenshots/display-settings.png)

| List view | High contrast, large |
|---|---|
| ![List view](docs/screenshots/list.png) | ![High contrast with large tiles](docs/screenshots/high-contrast.png) |

| Dark |
|---|
| ![Dark mode](docs/screenshots/dark.png) |

Keyboard: <kbd>Tab</kbd> moves through everything, <kbd>/</kbd> jumps to the search (in the administration to the search of the open tab), <kbd>Esc</kbd> closes menus and dialogs, and the arrow keys switch the tabs in the administration.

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
| `AZULEJO_BACKUP_DIR` | `/data/backups` | Directory for local backups, see [Backup and restore](#backup-and-restore) |
| `TZ` | `UTC` | Time zone for the backup schedule, e.g. `Europe/Berlin` |

### Home or outside: how detection works

Azulejo looks at the real client IP. Behind a reverse proxy it reads `X-Forwarded-For`, but **only when the request comes from a trusted proxy**, and walks the header from right to left so a client cannot fake an internal address.
If the client IP is in `AZULEJO_INTERNAL_NETWORKS`, you are at home.

**Nginx Proxy Manager** sends `X-Forwarded-For` by default. With NPM running in Docker on the same host, the defaults work. To be strict, set `AZULEJO_TRUSTED_PROXIES` to the NPM container's or host's IP and `AZULEJO_INTERNAL_NETWORKS` to your LAN, e.g. `192.168.178.0/24`.

The current result and your IP are shown in the page footer and in the tooltip of the network badge.

### SSO with EGroupware

1. In EGroupware, open *Admin → Applications → OpenID / OAuth2 server → Clients* and add a client:

   | Field (German label) | Value |
   |---|---|
   | Name | `Azulejo` |
   | Identifier (*Kennung*) | `azulejo`, this is the `OIDC_CLIENT_ID` |
   | Secret (*Geheimnis*) | A long random value, this is the `OIDC_CLIENT_SECRET`. Note it down before saving, EGroupware does not show it again. |
   | Redirect URI (*Weiterleitungsadresse*) | `https://portal.example.org/auth/oidc/callback` |
   | Grants (*Erlaubte Verfahren*) | *Authorization Code*. *Refresh Token* is not used, but does no harm. |
   | Limit scopes (*Gültigkeit (Scope) einschränken*) | *OpenID*, *E-Mail*, *profile* |
   | Status | Active (*Aktiv*) |
   | Token lifetimes | Keep the defaults. Azulejo uses the access token only during login, then its own session applies (`AZULEJO_SESSION_DAYS`). |

2. Add this to `environment` in `docker-compose.yml` and run `docker compose up -d`:

   ```yaml
   AZULEJO_BASE_URL: "https://portal.example.org"
   OIDC_EGROUPWARE_URL: "https://egw.example.org/egroupware"
   OIDC_CLIENT_ID: "azulejo"
   OIDC_CLIENT_SECRET: "secret-from-step-1"
   ```

   Azulejo does not need a discovery document for this, it fills in EGroupware's fixed endpoints
   (`/openid/endpoint.php/authorize`, `/access_token`, `/userinfo`).

3. Log in with *Mit EGroupware anmelden*. `docker logs azulejo` shows lines starting with `sso:` for every SSO login: which account was used, whether groups arrived, or why the login failed.

**Groups (optional).** EGroupware lists a separate `groups` scope. To request it, add *groups* to the scopes of the client in EGroupware **first**, then set `OIDC_SCOPES: "openid,profile,email,groups"`. The log shows after the next SSO login whether groups arrived. Once they do, they replace the user's groups in Azulejo on every SSO login. Without them, you manage groups and admin rights in Azulejo.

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
| `OIDC_LINK_EMAIL` | `true` | Link an existing account with the same email address on first SSO login |
| `OIDC_LINK_USERNAME` | `true` | Link an existing account with the same user name on first SSO login |
| `OIDC_GRAVATAR` | `false` | Also load profile pictures from gravatar.com, see [below](#profile-pictures) |

### How SSO logins find their account

You can create users first and let them sign in with SSO later. On the **first** SSO login Azulejo looks for an existing account that is not linked yet:

1. **Same email address**, if exactly one account has it. Not used if the provider marks the address as unverified (`email_verified`), or, with `OIDC_ISSUER`, does not say that it is verified.
2. **Same user name**, unless that account is an administrator or has a different email address.

Otherwise a new account is created. If the user name is taken, it gets a number, such as `anna-2`. From then on only the provider's fixed user ID (`sub`) counts, so later changes of name or address do not matter. Tiles, favorites, admin rights and the local password of a linked account are kept.

**Security:** whoever can enter someone else's address at the SSO provider can take over that person's Azulejo account, as long as it is not linked yet. If your users can change their own address there and you do not trust all of them, set `OIDC_LINK_EMAIL=false`.

**Two accounts for one person?** Set the same email address in the older account. Then, as an admin, delete the newer SSO account under *Verwaltung → Benutzer*; this also deletes its personal tiles and favorites. The next SSO login is linked to the older account.

### Profile pictures

If the provider sends a `picture` with the login, Azulejo shows it next to your name. Otherwise you see your initials. The picture is copied at every SSO login, so a new one appears after the next login. Only you can load your own picture. PNG, JPEG, WebP and GIF up to 2 MB work.

**EGroupware** sends the photo of the user's contact in the address book. The Azulejo container must be able to reach the EGroupware address in that link. For users without a photo, EGroupware sends a link to gravatar.com instead. Azulejo ignores it by default, because loading it tells an outside service a hash of the user's email address. Set `OIDC_GRAVATAR=true` to use these pictures.

The local admin keeps working when the SSO server is down.

## Backup and restore

Admins find everything under *Verwaltung → Sicherung*. By default Azulejo makes a local backup every day at 03:00 (set `TZ` to your time zone) in `/data/backups`. A backup missed because the container was off is made up for after the next start. A portal without any tiles is not backed up automatically.

**What is in it:** a consistent snapshot of the database (users, groups, tiles, favorites, profile pictures) and the logos in use. Every backup is read back and checked before it is listed or copied.

**What is not in it:** the environment variables, so keep your `docker-compose.yml` with the SSO secret somewhere safe too, and the backup settings themselves (`/data/backup.json`), because they contain the passphrase and the access to the backup and mail server.

**Encryption** (recommended, off by default): backups contain user data and password hashes. With a passphrase they are encrypted in the [age](https://age-encryption.org) format. Keep the passphrase outside of this device, without it the backups are lost.

### Backup server

Under *Sicherungsserver*, enter host, user and directory of any machine with SSH, such as a NAS. Azulejo uses SFTP, like current versions of `scp`.

1. Azulejo has its own SSH key. Add the line shown in the dialog to `~/.ssh/authorized_keys` of the user on the server. Put `restrict` in front of it if the key should not be able to open port forwardings or a terminal. A password works as well.
2. *Speichern und testen* shows the fingerprint of the server. Compare it once and confirm it. If the server later shows another key, Azulejo refuses to connect and reports it.

From then on every new scheduled or manual backup is copied after it was checked. If the server is not reachable, Azulejo tries again every hour. The list shows local backups and those on the server. Use a separate directory for each Azulejo installation.

### When something fails

Admins see a warning in the menu and in the *Sicherung* tab. Under *E-Mail bei Fehlern* you can also set up an email through your mail server (SMTP with STARTTLS or TLS; unencrypted only without a login). It is sent as soon as a backup or a transfer fails, then at most once a day while the problem lasts, and once more when everything works again. *Speichern und testen* sends a test message. The mail settings are stored in `/data/backup.json` as well.

Azulejo cannot report that it is not running at all. If you need that, monitor `/healthz` from another device.

### Retention

You set how many days, weeks and months to keep, separately for local backups and the server. The default is 7 / 4 / 6: the newest automatic backup of each of the last 7 days, 4 weeks and 6 months. Old backups are only deleted after a new one has succeeded. The newest one always stays, and manual backups are never deleted automatically.

### Restore

Open a backup in the list, or use *Importieren* for a file. Azulejo checks it first (complete, undamaged, not from a newer version) and shows what is in it. Only after you confirm, the current state is saved as a safety backup (the last 3 are kept) and replaced. Everyone has to log in again, with the passwords from the backup.

**New device:** start an empty Azulejo, log in as the initial admin, set up the backup server and restore from there. The new installation has a new SSH key, so its line has to be added on the server first. Afterwards set encryption, schedule, retention and email again.

**Nobody can log in?** The command line works without a login, also while the container is running:

```sh
docker exec azulejo /azulejo -list-backups
docker exec azulejo /azulejo -restore azulejo-20261224T020000Z-auto.tar.gz
```

For a backup encrypted with another passphrase than the configured one, add `-e AZULEJO_BACKUP_PASSPHRASE=...` after `docker exec`. `/azulejo -backup` makes a local backup.

## Development

```sh
go run .            # AZULEJO_DATA=./data go run .
go test ./...
```

The frontend is plain HTML, CSS and JavaScript in `web/`, embedded into the binary. No build step.

Images are built by GitHub Actions (`.github/workflows/docker.yml`) for `linux/amd64` and `linux/arm64` and pushed to `ghcr.io` on every push to `main` and for tags `v*`.

A tag such as `v1.2.3` also publishes a release with the programs for Linux (`.github/workflows/release.yml`). `packaging/build.sh 1.2.3` builds the same files locally into `dist/`.

## License

Azulejo is free software under the [GNU General Public License v3.0](LICENSE).
All Go dependencies use GPL-compatible licenses (BSD, MIT, Apache-2.0).

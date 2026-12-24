# Azulejo without Docker

Azulejo is a single program without dependencies. Every [release](https://github.com/SvenPausH/azulejo/releases) has it ready to download for Linux:

| File | For |
|---|---|
| `azulejo-linux-arm64.tar.gz` | Raspberry Pi 3 or newer with a **64-bit** system (`uname -m` shows `aarch64`) |
| `azulejo-linux-amd64.tar.gz` | PCs and servers with an Intel or AMD processor (`uname -m` shows `x86_64`) |

The steps below set it up as a systemd service, for example on Raspberry Pi OS, Debian or Ubuntu.

## Install

Download and check the file. On a PC, use `amd64` instead of `arm64`:

```sh
ARCH=arm64
cd "$(mktemp -d)"
curl -fLO "https://github.com/SvenPausH/azulejo/releases/latest/download/azulejo-linux-$ARCH.tar.gz"
curl -fLO https://github.com/SvenPausH/azulejo/releases/latest/download/SHA256SUMS
sha256sum -c --ignore-missing SHA256SUMS
tar xzf "azulejo-linux-$ARCH.tar.gz"
cd "azulejo-linux-$ARCH"
```

Create a user for the service and copy the files:

```sh
sudo useradd --system --user-group --home-dir /var/lib/azulejo --shell /usr/sbin/nologin azulejo
sudo install -m 755 azulejo /usr/local/bin/
sudo install -m 600 azulejo.env /etc/
sudo install -m 644 azulejo.service /etc/systemd/system/
```

Enter your settings, at least `AZULEJO_ADMIN_PASSWORD`, then start Azulejo. From now on it also starts with the machine:

```sh
sudo nano /etc/azulejo.env
sudo systemctl daemon-reload
sudo systemctl enable --now azulejo
```

Open `http://<host>:8080` and log in as `admin`.

| | |
|---|---|
| Settings | `/etc/azulejo.env`, all variables from the [README](../README.md#configuration) work. Restart the service after a change. |
| Data and backups | `/var/lib/azulejo` |
| Log | `sudo journalctl -u azulejo` |
| Restart | `sudo systemctl restart azulejo` |

The time zone of the backup schedule is that of the machine.

## Reverse proxy

Forward to port 8080 of the machine.

- **Proxy installed directly on the same machine:** forward to `127.0.0.1:8080` and set `AZULEJO_LISTEN=127.0.0.1:8080`. Then Azulejo can only be reached through the proxy.
- **Proxy in Docker** (such as Nginx Proxy Manager) **or on another machine:** forward to the IP address of the machine Azulejo runs on, for example `192.168.178.10:8080`, and keep `AZULEJO_LISTEN=:8080`. Inside a container, `127.0.0.1` is the container itself.

## Update

Download, check and unpack the new version as above, then:

```sh
sudo install -m 755 azulejo /usr/local/bin/
sudo systemctl restart azulejo
```

## Move from Docker

1. In the old installation, make a backup under *Verwaltung → Sicherung* and download it.
2. Stop the container (`docker compose down`, **without** `-v`, so the old data stays as a fallback). Both use port 8080.
3. Install Azulejo as described above. Copy your variables from `docker-compose.yml` to `/etc/azulejo.env`, written as `NAME=value`, but leave out `AZULEJO_DATA` and `AZULEJO_BACKUP_DIR`.
4. Log in as the initial admin and restore the file with *Verwaltung → Sicherung → Importieren*.
5. Set up the schedule, encryption, backup server and email again, they are [not part of a backup](../README.md#backup-and-restore).

## Command line

Where the README says `docker exec azulejo /azulejo`, use this instead:

```sh
sudo -u azulejo AZULEJO_DATA=/var/lib/azulejo azulejo -reset-admin
sudo -u azulejo AZULEJO_DATA=/var/lib/azulejo azulejo -list-backups
```

These commands do not read `/etc/azulejo.env`. If you changed `AZULEJO_ADMIN_USER` or `AZULEJO_BACKUP_DIR` there, add them in the same way as `AZULEJO_DATA`.

## Remove

```sh
sudo systemctl disable --now azulejo
sudo rm /etc/systemd/system/azulejo.service /usr/local/bin/azulejo
sudo systemctl daemon-reload
```

Your data in `/var/lib/azulejo` and the settings in `/etc/azulejo.env` stay until you delete them.

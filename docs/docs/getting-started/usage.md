# Usage

This guide covers the shortest path to a working Teldrive server.

## 1. Start from the generated sample config

Teldrive ships generated sample config files:

- [`config.sample.toml`](https://github.com/tgdrive/teldrive/blob/main/config.sample.toml)
- [`config.sample.yml`](https://github.com/tgdrive/teldrive/blob/main/config.sample.yml)

Copy one and adjust only the values you need first.

## 2. Minimal config

```toml
[db]
data-source = "postgres://teldrive:secret@localhost/postgres"

[jwt]
allowed-users = ["your_telegram_username"]
secret = "replace-with-a-random-secret"

[tg.uploads]
encryption-key = "replace-with-a-random-key"
```

Use your actual database connection string and Telegram username.

## 3. Generate secrets

Use the tool below to generate secure random values:

<SecretGenerator />

You can also generate a JWT secret manually:

```sh
openssl rand -hex 32
```

## 4. Run Teldrive

### With Docker

::: code-group

```yml [docker-compose.yml]
services:
  teldrive:
    image: ghcr.io/tgdrive/teldrive
    restart: unless-stopped
    ports:
      - "8080:8080"
    volumes:
      - ./config.toml:/config.toml:ro
```

:::

```sh
docker compose up -d
```

### From the binary

```sh
./teldrive run --config ./config.toml
```

You can also place the config at `$HOME/.teldrive/config.toml` and run:

```sh
teldrive run
```

## 5. First-time setup in the UI

1. Open `http://localhost:8080`
2. Log in with Telegram
3. Sync your channels in **Settings**
4. Select a default upload channel
5. Create an API key if you plan to use rclone or external automation

## Notes

- For local PostgreSQL setup, see [Prerequisites](/docs/getting-started/prerequisites).
- For exact flags and defaults, use the generated [CLI reference](/docs/cli/run).
- For rclone setup, use the dedicated [rclone guide](/docs/guides/rclone).

> [!NOTE]
> If login seems broken, check system time first. Telegram is sensitive to clock drift. You can enable automatic synchronization with `tg.ntp = true` or `--tg-ntp`.

## 5. Optional: username/password login

By default Teldrive signs you in through Telegram on every new browser session. If you want a username/password login instead (for example on devices where Telegram OTP is inconvenient), enable the password auth mode:

```toml
[jwt]
password-auth = true
```

or `--jwt-password-auth` / `TELDRIVE_JWT_PASSWORD_AUTH=true`.

What happens:

1. **First start (no users in the database).** Open the web UI. It shows a one-time bootstrap wizard: enter the username, display name and password you want, then verify your Telegram account once (QR or phone OTP). Teldrive creates the admin account with that username/password and stores the Telegram session so later logins do not need Telegram.
2. **Later starts.** The login page asks only for the username and password. Telegram OTP is no longer required.

Notes:

- `password-auth = false` (default) keeps the classic Telegram-only flow; the `/auth/password/*` endpoints return `404`.
- With `password-auth = true`, `POST /auth/login` (the Telegram session login) is rejected with `409 password auth required`. Telegram auth attempts are only accepted while no user exists.
- Passwords are hashed with bcrypt (cost 12); usernames are matched case-insensitively.
- A password must be 8–128 characters; a username 3–64 characters of letters, digits, `.`, `_` or `-`.
- Existing Telegram users without a password cannot log in with a password until they have one set; the bootstrap creates the first one.

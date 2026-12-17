# Telegram Support Bot

A self-hosted, single-owner support inbox for Telegram. Users write to a bot in a private chat; the project owner receives every request in their own private chat with the bot and replies by using Telegram's **Reply** action. Users never need to register, install anything, or leave Telegram.

The bot works as a reusable template: create one bot per project and run an independent copy of the service. Updates are received through Telegram Bot API long polling, so no public port, domain, or webhook is required.

## Features

- Private one-to-one conversations with the bot; group chats and other bots are ignored.
- Text, photo, voice, and video messages, relayed to the owner without truncation.
- Ticket categories chosen from an inline menu: Bug, Question, Idea, Feedback (labels are localized in the bot UI).
- Owner commands: `/open`, `/ideas`, `/spam`, `/help`; ticket lifecycle buttons: take to work, resolved, close without survey, spam/block, reopen.
- After **Resolved**, the author is asked whether the reply helped; **Yes** closes the ticket, **No** reopens it and notifies the owner.
- Durable SQLite state with persisted update offsets and ticket routing so restarts recover pending confirmations and avoid re-processing committed updates.
- One owner per state volume; changing `OWNER_TELEGRAM_ID` on an existing volume is rejected before polling starts.
- Single serial `getUpdates` poller that acknowledges updates only after they are fully processed.

## Quick start with Docker Compose

1. Create a new repository from this template (or clone your copy) and open its directory.
2. Create a dedicated bot via [/newbot in BotFather](https://t.me/BotFather). Do not reuse a token that another process is already polling.
3. Prepare the local settings file; it must stay on the server and never be committed.

   ```sh
   cp .env.example .env
   chmod 600 .env
   ```

4. Set `PROJECT_NAME` and `SUPPORT_BOT_TOKEN` in `.env`. Open a private chat with the new bot and press **Start**.
5. Get your numeric Telegram ID. If you already know it, skip to the next step. Otherwise leave `OWNER_TELEGRAM_ID` empty and run:

   ```sh
   docker compose run --build --rm bot id
   ```

   Send `/id` to the bot; it replies with your numeric ID. Stop the command with Ctrl+C. Setup mode does not accept tickets and does not grant ownership to anyone.

6. Put your ID into `OWNER_TELEGRAM_ID` (the person who answers requests) and start the service:

   ```sh
   docker compose up -d --build
   docker compose logs --tail=30 bot
   ```

7. Wait for the startup log line, then send `/start` from your owner account. You should see the owner help text. Before sharing the bot link, send a test question from another account and answer it.

For another project, use a separate directory, bot token, and Compose project name (for example, add `-p my-support` after `docker compose` in every command). Run only one process per bot token.

## Configuration

| Variable | Required | Description |
| --- | --- | --- |
| `SUPPORT_BOT_TOKEN` | Yes | Token from BotFather, in the form `123456:ABC...`. |
| `OWNER_TELEGRAM_ID` | Yes (normal mode) | Numeric Telegram ID of the single owner who receives tickets. |
| `PROJECT_NAME` | Yes | Display name shown in the greeting, up to 64 characters, one line. |
| `DATA_DIR` | No | Directory for the SQLite database. Defaults to `data` (inside the container: `/state/data`). |

Optional deep-link sources are supported via `https://t.me/<bot_username>?start=<source>`: `login`, `profile`, `import`, `bot`, and `idea` (pre-selects the Idea category). Do not put user IDs, order data, or tokens into links.

## Running without Docker

Requires Go 1.26 or newer. Export the variables from your `.env` and run:

```sh
set -a
. ./.env
set +a
go run .
```

For the first run with an empty `OWNER_TELEGRAM_ID`, use `go run . id`, then reload the environment and start normally. By default the database lives in `./data`; change it with `DATA_DIR`.

## Architecture overview

```text
main.go              Startup, config validation, Telegram client, command menus, setup ("id") mode
config.go            Environment parsing, token/owner validation, per-bot/owner database path isolation
poll.go              Serial getUpdates poller, offset acknowledgement, retry/backoff, update dispatch
internal/support/
  support.go         Service lifecycle, update filtering, idempotent receipts, DB open + migrations, Telegram send/relay
  messages.go        Incoming user/owner messages, greeting menu, ticket creation, flood limiting
  tickets.go         Ticket state machine, inline keyboards, owner lists/pagination, callbacks
  00001_support.sql  SQLite schema (contacts, tickets, routes, receipts)
*_test.go            Unit/integration tests with a mock Telegram API and temp SQLite
```

Flow of an update:

1. `poller.run` fetches batches via `getUpdates` and calls `Handle` for each update in order. The Telegram offset is advanced only after an update is processed.
2. `support.Service.Handle` filters updates to private user chats and owner chat callbacks, then processes them in a SQLite transaction.
3. An incoming user message is recorded in `contacts`/`tickets`, relayed to the owner with inline action buttons, and stored in `routes`. A two-step receipt (`confirm` then `done`) ensures the user gets a delivery confirmation exactly once, even across restarts.
4. The owner replies using Telegram's Reply action on a relayed message or ticket card. The bot resolves the route, checks ticket state, and relays the reply to the author via `sendMessage` or `copyMessage`.
5. Inline callbacks carry `ticket:revision:action`; stale or foreign buttons are rejected without changing state. `Resume` completes any pending confirmations after a restart.

Data and upgrades:

- SQLite stores the author's name, Telegram ID, message IDs, category, source, state, and delivery markers. Message texts and attachments remain in Telegram chats.
- On the `state` volume each bot ID is bound to one owner ID. Reissuing the token for the same bot keeps the database; changing the owner on an existing volume stops startup until the original `OWNER_TELEGRAM_ID` is restored.
- Upgrade with `git pull --ff-only && docker compose up -d --build`. Back up first:

  ```sh
  umask 077
  docker compose stop bot
  docker compose cp bot:/state/data ../support-backup
  docker compose start bot
  ```

- Use `docker compose stop` to stop the bot. `docker compose down -v` deletes the state volume with all tickets.

## Tests

```sh
go vet ./...
go test -race ./...
CGO_ENABLED=0 go build -o support-bot .
```

Tests use a temporary SQLite database and a local mock Telegram API; no real bot token or network access is required. The repository also includes invariant/fuzz tests for callback ownership and receipt replay idempotency.

## License

MIT — see [LICENSE](LICENSE).

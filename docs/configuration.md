# Configuration

Everything lobsta keeps is in one folder, `~/.lobsta` (set `LOBSTA_HOME` to use another).

| File | Contents |
|---|---|
| `config.toml` | Settings: models, search, sandbox, MCP servers |
| `telegram-token` | The bot token. Private |
| `exa-key` | Exa API key, if you added one. Private |
| `allowed-users` | Telegram accounts allowed to use the bot (written by pairing) |
| `system.md` | Optional: your own system prompt, replacing the built-in one |
| `chats/` | Conversations, one folder each, with the files sent and made in them |
| `update-check` | When lobsta last asked GitHub for its latest version, and the answer |

`lobsta setup` writes `config.toml`; `lobsta config` opens it in an editor and checks it.
Restart lobsta after a change. An annotated example with every option:
[`config.example.toml`](../lobsta/data/config.example.toml).

The model is told the date and time in the computer's timezone. If lobsta runs somewhere other
than where you are (a server), set yours when starting it: `TZ=Europe/Berlin lobsta`.

## Models

One `[models.NAME]` section per model; see [Models and servers](models.md).

| Setting | Default | |
|---|---|---|
| `base_url` | | Server address, ending in `/v1` |
| `model` | | The model's name on the server |
| `context` | `32768` | Context length in tokens. Conversations are compacted at about 60% of it |
| `vision` | `false` | The model can read images |
| `api_key`, `api_key_file`, `api_key_env` | | API key, if the server needs one |
| `timeout` | `900` | Seconds to wait for an answer (includes loading the model) |
| `extra` | | Request fields sent every time, e.g. `{ reasoning_effort = "high" }` for a cloud API. Thinking and sampling are best set on the server |

## Search

| Setting | Default | |
|---|---|---|
| `provider` | `"exa"` | `exa` or `none` (no web search) |
| `exa_api_key` | the `exa-key` file | Optional. Without it Exa's free tier is used, which is rate-limited. `lobsta setup` → "add an Exa key" saves one |

Keys can also be given as `…_file` or `…_env`, like model API keys.

## Sandbox

Python runs in a rootless Podman container per conversation, with internet access but not
the local network.

| Setting | Default | |
|---|---|---|
| `enabled` | `true` | `false`: no Python; a calculator instead |
| `image` | `"lobsta-sandbox:2"` | Built or downloaded by `lobsta sandbox build` |
| `memory` | `"2g"` | Memory limit (includes `/tmp`, where pip installs packages) |
| `disk` | `"5g"` | Size limit of the conversation's files (the rest of the system is read-only) |
| `cpus` | `2` | CPU limit |
| `timeout` | `120` | Seconds per Python run |
| `idle_minutes` | `15` | Remove unused containers after this long (files stay) |

## MCP servers

One `[mcp_servers.NAME]` section per server: a program lobsta starts and whose tools the model
can use. `lobsta mcp add NAME -- COMMAND` writes one after checking that the server starts;
`lobsta mcp` lists them, `lobsta mcp remove NAME` removes one. The keys are Codex's, so a
section from Codex's `config.toml` works as it is (lobsta ignores the Codex keys it doesn't use).

```toml
[mcp_servers.anilist]
command = "mcp-for-anilist"
enabled_tools = ["anilist_library", "anilist_search", "anilist_save"]
note = "Use the anilist tools for the user's anime and manga list."
```

| Setting | Default | |
|---|---|---|
| `command` | | The program (its full path if it isn't on lobsta's `PATH`) |
| `args` | `[]` | Its arguments |
| `env` | `{}` | Environment variables for it, like `{ API_KEY = "..." }`. Values of 8 characters or more are hidden in the log |
| `env_vars` | `[]` | Variables to pass on from lobsta's environment, like `["ANILIST_TOKEN"]`. Otherwise a server gets only the basic ones (`HOME`, `PATH`, `USER`, locale, `TMPDIR`, `XDG_*` folders), not lobsta's API keys |
| `enabled_tools` | all | Only these of its tools. Fewer tools help small models choose, and leave out what you don't want the model to do |
| `note` | | One line added to the system prompt, saying when to use these tools. Without it, the tools' own descriptions guide the model |

A server is started with lobsta and shared by all chats; if it stops, the next call starts it
again. A tool call that takes more than 2 minutes, or one stopped with `/stop`, is cancelled.
Only tools are used: a server's prompts and resources aren't. Only local servers (a program on
your computer); remote servers by URL aren't supported.

## Agent

| Setting | Default | |
|---|---|---|
| `max_steps` | `20` | Model calls per message (each search or Python run is one) before it must answer |

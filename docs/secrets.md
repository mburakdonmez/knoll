# Secrets

A team keeps its secrets on its relay: passwords, API keys, certificates and other values up to 64 KiB. The relay stores them encrypted. Rules decide who can see a secret, who can use it in a den, and who can read its value.

You manage secrets on the **Secrets** page of the app (the main menu, next to **Dens** and **Nodes**), in the relay UI (**Team** → **Secrets**), with the CLI (`knoll secret`) or with the MCP tools.

Secrets need a relay. A den on a node without a relay (local only) cannot use secrets.

## The Secrets page

The **Secrets** page shows the secrets of all your teams in one table. The desktop app shows it when a relay of one of your profiles has secrets. Each row has the name, the team, the tags, the last change, the expiry and what you can do: `use`, `read`, `write`, `manage`.

- Filter the table by team, by tag or with the search box.
- **New secret** asks for the team, then opens the editor.
- Select a row to open the details: versions, access and audit. The address is `/secrets/<relay>/<team>/<name>`. In the desktop app, `<relay>` is the name of the profile.
- **Team** → **Secrets** opens the same details pages.

When the key store of a relay is off, the page shows a note with a link to the **Secret store** card of the relay. When the store is locked, the page says "Secrets are locked" instead, with an **Unlock** link for the operator.

When any relay that you use has a locked store, every page shows a banner under the top bar. It names all locked relays. The operator gets an **Unlock** link for each relay: it opens the relay settings at the passphrase field. Other users read "Ask the relay operator to unlock them." **Dismiss** hides the banner for the session, until the list of locked relays changes. The banner asks the relays every minute, and at once after an unlock. A store that is off shows no banner.

## Quick start

```sh
# Store a secret. The value comes from stdin or a file, never from an argument.
printf '%s' 's3cret-pa55' | knoll secret set db-password --description "Postgres app user" --tag prod
knoll secret set tls-key --file ./server.key

# Use both in a new den: one as an environment variable, one as a file.
knoll den create --kind shell --secret-env DB_PASSWORD=db-password --secret-file tls-key

# In the den:
echo "$DB_PASSWORD"
cat /run/knoll/secrets/tls-key
```

The den must be in the team of the secret. Team secrets cannot attach to a local den. If the node of this machine is in a team, add `--team <team>` to `knoll den create`.

## What a secret is

| Part | Meaning |
|---|---|
| Name | 1 to 64 characters of `A-Z`, `a-z`, `0-9`, `_`, `.` and `-`. Unique in the team. |
| Value | Text or binary, up to 64 KiB. Lists never show it. |
| Description, tags | Free text, and tags for rules (`secret-tag:<tag>`) |
| Versions | Each change of the value makes a new version. The relay keeps the last 10 (`--secrets-versions`). You can restore an old version: the relay copies it to a new version. |
| Expiry | Optional date. The UI warns 14 days before it. An expired secret still works. |
| Audit | The relay records who did what, when and from where |

## Permissions

A secret is a resource of the team rules, like a node or a den. See [Teams and permissions](teams-and-permissions.md).

| Action | What it allows |
|---|---|
| `list` | See the name and the metadata |
| `use` | Attach the secret to a den. The den gets the value, the person does not see it. For a TOTP secret, also **Show code**: the current code, never the seed. |
| `read` | Reveal the value |
| `write` | Create the secret, change it, make a new version, restore a version |
| `delete` | Delete the secret and all its versions |
| `manage` | Change the rules of this secret, and see its audit |

Any action also shows the name of the secret.

| Role | Default on secrets |
|---|---|
| owner, manager | Every action. Rules do not apply. |
| member | `list` and `use` (team setting `member_secret_actions`) |
| viewer | Nothing |

Rule resources for secrets: `secret:<name>`, `secret:*` and `secret-tag:<tag>`. Examples:

```sh
# The ops group can read the production secrets.
knoll rule add --subject group:ops --resource secret-tag:prod --allow read

# Ann cannot use the database password.
knoll rule add --subject user:ann@example.com --resource secret:db-password --deny use

# A person with manage on one secret changes its rules without the team rules page.
knoll secret access db-password --subject group:ci --allow use
```

The relay checks every secret call. A node never decides who can get a value.

## Secrets in a den

Attach a secret to a den when you create it, or later. A change applies on the next start of the den.

| Target | Where the value goes |
|---|---|
| Environment variable (`--secret-env NAME=secret[@version]`) | `/run/knoll/secrets.env`. Login shells, terminals, `exec` with `shell` and the shells of the XFCE terminal read this file. Programs that the desktop menu starts do not get the variables. Use a file for them. |
| File (`--secret-file secret[@version][:file name]`) | `/run/knoll/secrets/<name>`, mode `0400`, owned by the den user |

Without `@version`, each start takes the current version.

How a start works:

1. The node asks its relay for the values of the den. The relay checks that the person who attached each secret still has `use` on it. If that person lost `use` or left the team, the start fails with a message that names the secret and the person.
2. The node starts the container.
3. The node writes the values into `/run/knoll`, a memory file system (`tmpfs`) of the den. It sends the values on the standard input of a process in the den, never as a command argument and never as a container environment variable.
4. The node forgets the values. It never writes them to its database, its logs or its jobs.

A restart does step 1 before it stops the den. If the node cannot get the values, the restart fails and the den continues to run.

When the den stops, the memory file system and the values are gone. When a node or its runtime restarts a running den, the node gets the values again.

Inside the den, the user `knoll` has `sudo`. So treat every person who can `use` a den as a person who can read its secrets.

## Use secrets in a running den

Put a secret into a den that runs now, without a restart. You need `use` on the den and `use` on the secret. You do not need `read`: the value goes from the relay to the node and into the den. It never goes to your browser, your clipboard or your terminal.

In the app, open the den and select **Secrets** in its header. The **Display** tab has the same list behind its key button. Search for a secret of the team of the den, then select an action:

| Action | Dens | What the node does |
|---|---|---|
| **Copy to den clipboard** | Desktop | Puts the value in the X clipboard of the den. Press Ctrl+V in the den. **Clear after 30 s** (on by default) empties the clipboard when it still holds the value. The VNC server does not send this clipboard change to the viewer. A TOTP code: the clear comes at the code expiry, or after 30 s if that is sooner. |
| **Write to file** | All | Writes the value to `/run/knoll/secrets/<name>` when the den has this memory file system, else to `/tmp/knoll-secret-<name>`. Mode `0600`, owned by the den user. Other paths: `/tmp/knoll-secret-<name>`, or a path in `/tmp` or `/home/knoll`. **Delete after 10 minutes** is on by default. The result shows the path and a line for the shell. A TOTP code: the file holds the code without a new line, and the node deletes it at the code expiry, or after the delay if that is sooner. |
| **Type it** | Desktop | Types the value into the focused window with fixed typing. Use it for apps that block paste. A TOTP code: the node types the code. |

For a TOTP secret, choose **Code** (the default) or **Secret** before the action. **Code** puts the current code in, **Secret** puts the stored otpauth URI in. See [TOTP secrets](#totp-secrets).

The clipboard and typing actions take text secrets only, and they drop one new line at the end. A file gets the value as it is.

Use the file in the den:

```sh
export DB_PASSWORD="$(cat /tmp/knoll-secret-db-password)"
```

With the CLI or MCP:

```sh
knoll den secret desk db-password --clipboard               # --clear-after 30s (0 keeps it)
knoll den secret dev db-password --file                     # --delete-after 10m (0 keeps it)
knoll den secret dev tls-key --file /run/knoll/secrets/tls.key
knoll den secret desk db-password --type
knoll den secret desk github-otp --type                     # a TOTP secret: the current code
knoll den secret dev github-otp --file --value secret       # the otpauth URI, not a code
```

The MCP tool is `use_secret_in_den`. It answers with the path and the times, never with the value. Its `value` field is `otp` (default) or `secret`. Only TOTP secrets use it.

How it works:

1. The relay checks `use` on the den and on the secret, like an attach. It makes a one-time grant for this call only and sends it to the node in `X-Knoll-Secret-Use`. A client copy of this header never gets through.
2. To type a secret, the node first waits until the other typing in the den ends, at most 30 s. After that time, the call fails with 409, and nothing is typed. The node then asks the relay for the value with its node token and the grant (`POST /api/v1/nodes/{id}/secrets/use`). The relay checks again that you still have `use`, takes the current version and writes the audit entry `use_clipboard`, `use_file` or `use_type`.
3. The node sends the value on the standard input of a process in the den. The value is never a command argument, so `ps` does not show it.
4. A process in the den does the delete or the clear later. It deletes the file only when it is still the same file, and clears the clipboard only when it still holds the value.
5. A typed secret with characters outside ASCII needs spare keys in the keymap of the den, and `python3`. Knoll removes the characters from the keymap 5 s after the last key, and the call ends after that. After a cancel it does the same. An app that does not read its keys in these 5 s can get a wrong or incomplete secret, and the call does not fail. The same can occur with an ASCII character that the keyboard layout of the den does not have. See [Characters outside ASCII](agents-mcp.md#characters-outside-ascii). A secret that needs more spare keys than the keymap has is refused. A secret that is too long to type is refused too: about 5,000 characters are possible.
6. The node also records each pending delete: the den, the path, the inode and the time, never the value. A stop deletes the pending files of the den first. A start and a node start delete the files whose time is over, and start a new timer for the others. So a file in `/tmp` does not stay on the disk of a stopped den. The stop waits at most 10 seconds for these deletes: if the den does not answer, a file can stay until the next start.

Errors:

| Answer | Cause |
|---|---|
| 403 | You may not use the den (for example, a viewer), you may not use the secret, or the secret is in another team |
| 404 | The secret does not exist, or you may not see it |
| 409 | The den is local (no relay), does not run, or has no display for the clipboard and typing. Or the secret is not text. Or, for typing, other typing in the den did not end in 30 s. |
| 503 | The key store of the relay is locked or off |

The node API is `POST /api/v1/dens/{id}/secrets/use` with `{secret, team, action, path, delete_after_sec, clear_after_sec, value}` (node feature `secret_use`). Only a call through a relay works.

## TOTP secrets

A TOTP secret keeps the seed of a one-time code (RFC 6238), for example the second factor of a web account. The relay makes the codes. By default, a use of the secret gives the current code, not the seed. You can still choose the seed.

### The value

Give one of these:

- An `otpauth://totp/` URI, for example from the QR code of the web site: `otpauth://totp/GitHub:ann?secret=JBSWY3DPEHPK3PXP&issuer=GitHub`.
- A base32 seed, for example `JBSW Y3DP EHPK 3PXP`. Blanks, `-`, `=` and lower case are allowed.

Defaults: SHA1, 6 digits, 30 s. A URI can set `algorithm=SHA256` or `SHA512`, `digits=8`, and a `period` from 1 to 300 s. The relay checks the value and refuses a bad seed, an `otpauth://hotp/` URI and other digits.

The relay stores a normalized URI: `otpauth://totp/<label>?secret=<BASE32>&issuer=<issuer>&algorithm=SHA1&digits=6&period=30`. Lists show the issuer, the account, the digits and the period, never the seed.

### Set a TOTP secret

- In the UI, turn on the **TOTP** switch in the editor. Paste the URI or the seed, or open a QR code image.
- With the CLI, add `--totp`. The value comes from stdin or `--file`, as for every secret:

```sh
printf '%s' "$OTPAUTH_URI" | knoll secret set github-otp --totp
knoll secret ls                                  # KIND: TOTP (GitHub: ann, 6 digits, 30 s)
```

A new value keeps the kind. `--plain` with a new value makes the secret plain again. `--totp` does not work with `--generate`. A restore copies the kind of the old version.

### Use a TOTP secret

Each use in a running den (the app, `knoll den secret`, `use_secret_in_den`) has a choice:

| Choice | Clipboard | File | Type |
|---|---|---|---|
| **Code** (default, `otp`) | The current code. The clear comes at the code expiry. | The code without a new line. The node deletes the file at the code expiry. | The node types the code. |
| **Secret** (`secret`) | The otpauth URI | The otpauth URI | The node types the otpauth URI. |

A given clear or delete time still applies when it is sooner than the code expiry.

The 3 s rule: when fewer than 3 s of the code are left, the relay waits for the next code (at most 3 s). So a code always has time to work.

### Attach keeps the secret

An attach (`--secret-env`, `--secret-file`, `attach_secret_to_den`) gives the den the stored otpauth URI, not a code. A code expires in 30 s, but an attach applies at each start. A tool in the den makes codes from the URI:

```sh
oathtool --totp -b "$(sed -n 's/.*secret=\([A-Z2-7]*\).*/\1/p' /run/knoll/secrets/github-otp)"
python3 -c 'import pyotp,sys; print(pyotp.parse_uri(open(sys.argv[1]).read()).now())' /run/knoll/secrets/github-otp
```

### Show code and Reveal

| Action | Needs | Gives | Audit |
|---|---|---|---|
| **Show code** (UI), `knoll secret otp <name>`, MCP `get_secret_otp` | `use` | The current code and its expiry, never the seed | `otp_show` (without the code) |
| **Reveal** (UI), `knoll secret get <name> --reveal` | `read` | The stored otpauth URI (the seed) | `reveal` |

`knoll secret otp` writes only the code on stdout, for scripts, and `valid for N s` on stderr. `--json` gives the full answer. The relay API is `POST /api/v1/teams/{team}/secrets/{name}/otp` with `{}`. It answers 409 for a secret that is not TOTP.

### The clock check

A code is correct only when the relay clock is correct. The relay compares its clock with the HTTP `Date` header of its release source (`api.github.com`, or the `KNOLL_UPDATE_BASE` mirror). When the difference is more than 5 s, the relay logs a warning and the **Secret store** card of the relay shows it. The operator sees it in `GET /api/v1/admin/secrets` (`clock`).

The relay does the check when the operator opens the card or when a person or a den gets a code, at most each 6 hours. After a failed check (for example, no internet), it tries again after 15 minutes. The check uses no new network host: the relay already uses its release source for install files and updates.

## Encryption

Knoll uses envelope encryption:

- Each version of each secret has its own random data key. AES-256-GCM encrypts the value with it.
- The relay **master key** encrypts (wraps) each data key, also with AES-256-GCM.
- The additional data of both steps is the team, the secret and the version. A value that someone copies to another secret, team or version does not decrypt.
- `relay.db` keeps only the encrypted values and the wrapped data keys.

## Where the master key lives

The relay operator chooses the store on the relay details page (**Relays** → **Details** → **Settings** → **Secret store**), or with `knoll admin secrets use <store>`. The relay keeps this choice in `relay.db`, and it replaces `--secrets-store` (also `KNOLL_SECRETS_STORE` and `secrets_store` in `config.json`). It works like the signup mode: select **Use the --secrets-store flag** to let the flag decide again. Secrets stay off until the store works.

| Store | Where | Use it for |
|---|---|---|
| `auto` (default) | macOS: `keychain`. Windows: `dpapi`. Linux: `systemd-creds` under systemd when the relay can use it (as root, with systemd 256 or later, or with a credential from the unit), else `file`. | Most relays |
| `keychain` | A generic password item in the macOS Keychain of the user that runs the relay (`knoll-relay-secrets`). Knoll makes and reads the item with `/usr/bin/security`, so the item trusts that program and not `knoll`: the desktop app and a `knoll serve` of the same user read the same key. | A relay in the desktop app or under launchd on a Mac |
| `dpapi` | `$KNOLL_HOME/relay/secrets.key.dpapi`, encrypted with Windows DPAPI for the account that runs the relay | A relay on Windows. DPAPI works for a service account without an interactive logon. Credential Manager does not always do that. |
| `secret-service` | The default collection of the Secret Service of the desktop session (GNOME Keyring, KWallet) | A relay in a Linux desktop session |
| `systemd-creds` | As root or with systemd 256 or later: `$KNOLL_HOME/relay/secrets.key.cred`, encrypted by systemd with the TPM2 or the host key. Else: `$KNOLL_HOME/relay/secrets.key.wrapped`, sealed with the credential `knoll-relay-wrap` that root makes one time (see below). | A Linux relay that runs as a systemd service |
| `file` | `$KNOLL_HOME/relay/secrets.key` (mode 0600), encrypted with a passphrase (Argon2id). The passphrase comes from `--secrets-passphrase-file`, or an operator types it (see [The unlock model](#the-unlock-model)). | Containers and other hosts |
| `file:plain` | Same file without encryption. The relay logs a warning at each start. | Tests only |

### Choose the store in the UI

1. Open **Relays** → **Details** → **Settings**.
2. In **Secret store**, look at the list. Each store shows **Available** or **Not available** on this relay host, with the reason.
3. Select a store, then select **Use this store**.
4. Answer the questions of the dialog:
   - `file` without a passphrase file: type a new passphrase two times.
   - `file:plain`: type `file:plain`. The key is then stored without encryption.
   - The relay has a master key: confirm the move. The relay saves the key in the new store, reads it back and compares it. Only then does it remove the key from the old store. If a step fails, the key stays where it was.

The relay checks each store without side effects: the OS, the `systemd-creds` binary and version, root, the D-Bus session, the unit of the service. It reads no key and writes nothing.

The card also shows the state (**Ready**, **Locked**, **Key missing**, **Error**, **Off**), the store, where the key is, when the relay made its first key, the last rotation, and the secret and version counts. It has these actions: **Rotate key**, **Back up key**, **Restore from backup**, **Unlock** and **Lock now**. Each action writes an entry in the audit of the relay.

### The unlock model

When you choose `file` in the UI and the relay has no `--secrets-passphrase-file`, you type the passphrase. The relay never writes it to disk:

- The relay keeps the passphrase in memory only, to seal the key again after a rotation or a restore.
- After each restart, secrets are **locked**. The card shows **Unlock**: type the passphrase there, or run `knoll admin secrets unlock`. Until then, secrets do not work: a den that uses secrets does not start, and the team pages say that secrets are locked.
- **Lock now** removes the key and the passphrase from memory at once.
- The relay allows 5 unlock tries a minute.

Tradeoff: nobody who copies the relay data (`relay.db` and `secrets.key`) can read a secret without the passphrase, and the host needs no setup. But a restart (also an update of the relay) stops secrets until an operator unlocks them. For starts without help, use `--secrets-passphrase-file`, `systemd-creds`, `keychain` or `dpapi`.

To change the passphrase, choose `file` again and type the new passphrase.

### systemd-creds for a relay that does not run as root

`systemd-creds encrypt` and `decrypt` need root before systemd 256. A relay service with `User=` or `DynamicUser=yes` then cannot use them. For this relay, the UI shows `systemd-creds` as **Not available**, with host steps:

1. Run the commands on the relay host one time. The copy button copies them.
2. Select **Check again**. The store is now **Available**.
3. If the relay uses `file` with a typed passphrase, unlock it after the restart.
4. Choose `systemd-creds`.

The commands for the service `knoll-relay.service` (the UI shows them for the unit of your relay):

```sh
sudo install -d -m 0700 /etc/credstore.encrypted
head -c 32 /dev/urandom | base64 | sudo systemd-creds encrypt --name=knoll-relay-wrap - /etc/credstore.encrypted/knoll-relay-secrets-wrap
sudo install -d /etc/systemd/system/knoll-relay.service.d
printf '[Service]\nLoadCredentialEncrypted=knoll-relay-wrap:/etc/credstore.encrypted/knoll-relay-secrets-wrap\n' | sudo tee /etc/systemd/system/knoll-relay.service.d/knoll-secrets.conf >/dev/null
sudo systemctl daemon-reload
sudo systemctl restart knoll-relay.service
```

They make a random key, encrypt it with systemd (the TPM2, else the host key `/var/lib/systemd/credential.secret`, which `systemd-creds` makes when it is missing), and give it to the service. At each start, systemd decrypts it into `$CREDENTIALS_DIRECTORY/knoll-relay-wrap`, which only the service can read. The relay seals the master key with it in `secrets.key.wrapped`. A rotation needs no root.

To remove it: delete the drop-in and the credential file, then run `sudo systemctl daemon-reload`. Move the key to another store first.

For a relay service that runs as root, or with systemd 256 or later, the store works without host steps. To give the key to the process only through the unit, add `LoadCredentialEncrypted=`. Then the relay reads the key from `$CREDENTIALS_DIRECTORY`:

```ini
[Service]
LoadCredentialEncrypted=knoll-relay-secrets:/var/lib/knoll/relay/secrets.key.cred
```

### Start without help: a passphrase file

For a container or a host without systemd, use the `file` store with a passphrase file. With systemd, give the passphrase as a credential. `%d` is the credentials folder of the unit:

```ini
[Service]
LoadCredential=knoll-secrets-passphrase:/etc/knoll/secrets-passphrase
ExecStart=/usr/local/bin/knoll serve --relay-host --secrets-store file --secrets-passphrase-file %d/knoll-secrets-passphrase
```

The first start of a relay with a working store makes a new master key. When the store has no key but `relay.db` has secrets, the relay does not make a new key. Secrets stay off, and the card tells you to restore a backup.

## Operator commands

```sh
knoll admin secrets status                    # store, health, where the key is, key dates, counts
knoll admin secrets stores                    # each store: available on the relay host, or why not, and host steps
knoll admin secrets use systemd-creds         # choose the store; a loaded key moves (asks first, --yes to skip)
knoll admin secrets use file                  # asks for a new passphrase two times (unlock model)
knoll admin secrets use --flag                # the --secrets-store flag applies again
knoll admin secrets unlock                    # after a restart of a relay with the unlock model
knoll admin secrets lock                      # remove the key and the passphrase from the relay memory
knoll admin secrets rotate-key                # a new master key; the relay rewraps every data key
knoll admin secrets export-backup --out knoll-secrets.backup
knoll admin secrets import-backup knoll-secrets.backup
```

- A passphrase never goes in an argument. The commands read it from the terminal (hidden), from the first line of `--passphrase-file <local file>`, or from the first line of stdin.
- `rotate-key` does not decrypt the values. It rewraps the data keys with the new master key, in one database transaction. Old backups do not open the secrets after it. Make a new backup.
- `export-backup` writes the master key, encrypted with a passphrase that you type (Argon2id and AES-256-GCM). **Back up key** in the UI downloads the same file.
- `import-backup` (**Restore from backup** in the UI) adds the keys of a backup to the ring. The relay first makes sure that the keys open every secret.
- `migrate --to <store> [--passphrase-file <path on the relay host>]` is the older form of `use`. It still works.

CAUTION: Keep a backup of the master key, and keep the backup apart from `relay.db`. Without the master key or a backup, nobody can read the secrets, the relay operator included.

`GET /api/v1/relay/info` shows `enabled` and `locked` to callers that are not the operator. `locked` is true when the store is set up and waits for the passphrase. The operator also gets `store`, `health` and `detail`. The operator API is `GET /api/v1/admin/secrets`, `GET /api/v1/admin/secrets/stores`, and `POST /api/v1/admin/secrets/store`, `unlock`, `lock`, `rotate-key`, `export`, `import` (relay feature `secrets_admin`). Everyone else gets HTTP 403. Responses, logs and audit entries never hold a passphrase or key material. Only the export holds the sealed backup.

## Threat model

| Case | Result |
|---|---|
| Someone steals `relay.db` only | They get encrypted values and wrapped keys. Without the master key, they cannot read a value. |
| Someone steals the master key only | They cannot read a value without `relay.db`. |
| Someone steals both, or controls the relay host | They can read every value. |
| The relay operator | The operator controls the relay process and the master key store. So the operator can read the values in principle, also when no rule allows it. Use a relay that you run yourself, or one whose operator you trust. Through the API, the operator gets only the actions of their role in each team. |
| A node | A node gets only the values of its own dens, and only when the person who attached them still has `use`. A node that someone controls can keep the values that it gets. |
| A person with `use` on a den | They can read the secrets of that den from inside it (`sudo`). |
| Logs, jobs, `docker inspect` | Knoll does not put values in them. `docker inspect` shows the `tmpfs` mount of `/run/knoll`, not its content. |

## Audit

The relay records each reveal, each use at a den start (also refused ones), each use in a running den (`use_clipboard`, `use_file` with the path, `use_type`, and refused ones as `use_denied`), each **Show code** of a TOTP secret (`otp_show`), each change, version, restore and delete, each attach, and each rule change on a secret. An entry has the time, the person, the secret, the den and node, and the client address. For a TOTP secret, the detail of a use in a running den is `otp` or `secret` (a file: `<path>, otp`). An entry never holds a code.

- People with `manage` on a secret see its audit (**Audit** in the UI, `knoll secret audit <name>`).
- Owners and managers see the audit of the whole team (`knoll secret audit`).
- The relay operator sees the audit of every team (`GET /api/v1/admin/secrets/audit`, `knoll admin secrets audit`). It also has the key store actions, without a team: `key_store`, `key_unlock`, `key_unlock_failed`, `key_lock`, `key_rotate`, `key_backup` and `key_restore`.

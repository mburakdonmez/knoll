---
name: knoll-secrets
description: Give a Knoll den a password, API key, token or certificate from the team secrets, without seeing or printing the value. List the secrets you may use, attach one as an env variable or a file and restart the den, or put one into a running den as a file, the clipboard or typed keys. Use it whenever a task in a den needs a credential.
---

# Knoll secrets

A team keeps its secrets on its relay, encrypted. A den gets the value at each start. You do not need to see the value to use it.

## Rules for agents

1. Never ask the user to paste a password or a token into the chat. Ask them to store it as a team secret.
2. Never print a secret value, write it to a log, put it on a command line, or copy it into a file of the den.
3. Never reveal a value unless the user asks for that value. A reveal writes an audit entry on the relay.
4. Use the name of the secret in commands, not its value.

## Use a secret in a den

1. List the secrets that you may see:

   ```sh
   knoll secret ls --json
   ```

   MCP: `list_secrets`. Pick a secret with `use` in `allowed`.
2. Attach it, as an env variable or as a file:

   ```sh
   knoll den secrets dev --secret-env DB_PASSWORD=db-password
   knoll den secrets dev --secret-env DB_PASSWORD=db-password --secret-file tls-key:server.key
   ```

   MCP: `attach_secret_to_den` with `den`, `secret` and `env` or `file`.
3. Stop and start the den. The den gets the values at the start:

   ```sh
   knoll den stop dev
   knoll den start dev
   ```

   MCP: `stop_den`, then `start_den`.
4. Use the value inside the den without printing it. Env variables are set in login shells (`knoll den exec dev --sh '...'`, MCP `exec` with `script`). Files are in `/run/knoll/secrets/`.

   ```sh
   knoll den exec dev --sh 'psql "postgresql://app:$DB_PASSWORD@db/app" -c "select 1"'
   ```

For a new den, attach the secrets at create time:

```sh
knoll den create --kind shell --name dev --secret-env DB_PASSWORD=db-password --secret-file tls-key --json
```

Notes:

- With `--secret-env` or `--secret-file`, `knoll den secrets` replaces the whole list. Give all secrets that the den needs. MCP `attach_secret_to_den` adds one and keeps the others.
- `knoll den secrets dev` without flags shows what is attached. `--clear` detaches all.
- `name@2` pins version 2. Without a version, the den gets the current version at each start.
- Secrets need a relay. A local den is in no team and cannot use secrets, also on a node that is in a team. Create the den with `--team TEAM`, or with `--node` and the `ref` of a team node (MCP: `node`). People in the team can see that den, so ask the user before you make it.

## Use a secret in a running den

Do this when the den must not restart. You need `use` on the den and on the secret. You do not need `read`. The value goes from the relay into the den and never to you.

Write it to a file (mode 0600, owner knoll). Knoll deletes the file after 10 minutes. `--delete-after 0` keeps it:

```sh
knoll den secret dev db-password --file
knoll den secret dev db-password --file /home/knoll/.pgpass --delete-after 1h
```

Read the file in the den without printing it:

```sh
knoll den exec dev --sh 'export DB_PASSWORD="$(cat /tmp/knoll-secret-db-password)" && ./migrate'
```

On a desktop den, put it in the clipboard (cleared after 30 seconds), or type it into the focused field:

```sh
knoll den secret desk db-password --clipboard
knoll den secret desk db-password --type
```

MCP: `use_secret_in_den` with `den`, `secret`, `action` (`clipboard`, `file` or `type`), `path`, `delete_after_sec` and `clear_after_sec`. The answer has the path and times, never the value.

The default file is `/tmp/knoll-secret-<secret>`. Other paths: `/run/knoll/secrets/<name>`, or a path in `/tmp/` or `/home/knoll/`. The secret audit shows each use as `use_file`, `use_clipboard` or `use_type`.

## TOTP secrets (one-time codes)

A TOTP secret keeps the seed of a second factor. `kind` is `totp` in `knoll secret ls --json` and in MCP `list_secrets`. The relay makes the codes (default SHA1, 6 digits, 30 s). TOTP secrets need Knoll 0.2.15 on the relay.

Get the current code. It needs `use`, not `read`. You get the code, never the seed. The relay writes an audit entry (`otp_show`):

```sh
CODE=$(knoll secret otp github-otp)    # stdout: only the code. stderr: valid for N s
knoll secret otp github-otp --json
```

MCP: `get_secret_otp` with `secret` (and `team`). The answer has `code`, `expires_in` and `expires_at`.

Put the code into a running den. The code is the default:

```sh
knoll den secret desk github-otp --type                  # types the current code
knoll den secret desk github-otp --clipboard             # cleared when the code expires
knoll den secret dev github-otp --file --value secret    # the otpauth URI, not a code
```

MCP: `use_secret_in_den` with `value` `otp` (default) or `secret`. Plain secrets ignore `value`. With fewer than 3 s left, the relay waits for the next code.

An attach (`--secret-env`, `--secret-file`, `attach_secret_to_den`) gives the otpauth URI (the seed), not a code, because a code expires in seconds. A tool in the den makes codes from it, for example `oathtool --totp -b <seed>` or `pyotp.parse_uri`.

Store one only when the user asks. The value is an `otpauth://totp/` URI or a base32 seed, on stdin or in a file:

```sh
printf %s "$OTPAUTH_URI" | knoll secret set github-otp --totp
```

`--plain` with a new value makes it plain again.

## Store a new secret

Only when the user asks. The value never goes on the command line:

```sh
knoll secret set api-token --generate --length 40
knoll secret set tls-key --file ./server.key
printf %s "$VALUE" | knoll secret set db-password --description "Main database"
```

`--generate` makes a random value and does not print it.

## When something fails

| Error | Do this |
|---|---|
| `forbidden` on attach | You need `use` on the secret. Ask a manager of the team, or pick another secret. |
| The secret is not in the list | You do not have `list` on it, or it is in another team. Try `--team`, or ask a manager. |
| The den does not start | An attached secret was deleted. Run `knoll den secrets dev` and attach another secret. |
| `needs_upgrade` | Secrets need a relay and nodes from Knoll 0.2.4. A secret in a running den needs Knoll 0.2.12 on the node. TOTP codes need Knoll 0.2.15 on the relay. Tell the user. |
| `conflict` on `knoll secret otp` or `get_secret_otp` | The secret is not a TOTP secret. Use it as a plain secret. |
| `conflict` on a secret in a running den | The den is local, does not run, or has no display for `clipboard` and `type`. Use a den of a team node, start it, or use `file`. |

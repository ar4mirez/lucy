---
id: site-how-to-vault
title: Store secrets in the vault
status: active
version: 2
owner: ar4mirez
requirements: []
---

# Store secrets in the vault

Start the [daemon](../concepts.md#the-terms) so it can audit changes. The first successful
`lucy vault set` creates the encrypted vault in `vault/` under lucy's data directory and sets its
passphrase. Later writes use that same passphrase.

For unattended use, put a strong passphrase in a regular file outside lucy's data directory and
keep a copy in your password manager. Set `pass_file` to the file's path and `secret_file` to
the path of a private file containing the value to import. Set the passphrase file to mode `0400`.

```sh
chmod 400 "$pass_file"
lucy vault set --org acme --passphrase-file "$pass_file" service-token < "$secret_file"
lucy vault ls --org acme
```

You should see `set: acme/service-token`. The list shows the entry's name and timestamp.
The [coding Flight](../get-started/coding-flight.md#3-store-the-credential) shows the full commands
for a Claude token or API key.
You can also pipe the value from your password manager directly into `lucy vault set`. With no
`--passphrase-file`, lucy prompts for the passphrase on the terminal with echo off.

There is no command to change or recover the passphrase. Lose it and you must store the
credentials again in a new vault.

Never pass the credential or vault passphrase in command-line arguments or environment variables.
Keep both out of shell history and resource files. The passphrase-file flag takes the path.

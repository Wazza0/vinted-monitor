# Security

## Report a vulnerability

Please don't open a public issue. Use **Report a vulnerability** on this repository's **Security** tab, and include the steps to reproduce it.

Fixes go into the latest version only.

## What to know when running it

- The dashboard has no login and is meant for `127.0.0.1`. Anyone who can reach it can read your sales and change your settings.
- `config.json` can hold bot tokens and webhook addresses, and the hub data file holds buyer names. Git ignores both `config.json` and `hub-data.json`, but not other file names you choose.
- Prefer `url_env` and `bot_token_env` to storing secrets in the config file.

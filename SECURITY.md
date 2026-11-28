# Security

Report vulnerabilities privately using **Security → Report a vulnerability** on GitHub. Include the affected version, impact and a minimal reproduction with synthetic data. For ordinary bugs, use an issue.

Keep bot tokens, master keys, browser profiles, database copies and browser network captures private. Browser profiles can contain LUX MED session cookies. The Mini App uses your Telegram identity and your assigned browser session. The private control API should stay on loopback.

The watcher can store encrypted LUX MED credentials if you opt into saved login. Keep the encryption key separate from database backups. Switching back to Chrome removes the saved credentials from the active database. Apply your own backup retention policy to existing copies.

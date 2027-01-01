# Help

Start here: run `karya doctor` in your project. It checks your version, models, keys and server, and says what is wrong.

## Install

**`karya: command not found`**
Open a new terminal. If it is still missing on macOS or Linux, add this line to your shell profile (`~/.zshrc` or `~/.bashrc`):

```sh
export PATH="$HOME/.local/bin:$PATH"
```

**How do I update?**
Run the install command again, or `npm install -g @muthuishere/karya@latest`.

**I updated, but I still see the old version**
The old one is still running in the background. Type `/quit`, then run this on macOS or Linux. It stops Karya's servers in every folder, so let running work finish first. Your sessions are kept.

```sh
pkill -f "karya serve"
karya continue
```

On Windows, close Karya and wait: the server stops by itself after 30 minutes without use.

**How do I remove it?**
Delete the `karya` program (or `npm uninstall -g @muthuishere/karya`). Settings are in `~/.karya/` and `~/.config/karya/`. Each project's sessions are in its `.karya/` folder.

## Models and keys

**Which models can I use now?**
`karya connect` lists every provider. `✓` means ready, `✗` says what is missing. In Karya, `/models` lists the models.

**`rejected the key (401)`**
The API key is wrong or expired. Run `karya connect <provider>` to set a new one, or pick another model with `/models`.

**`$..._API_KEY not set`**
No key yet. Run `karya connect <provider>`.

**`out of credit (402)` or `rate limited (429)`**
This comes from the model provider, not from Karya. Add credit, wait, or switch with `/models`.

**`npx or codex-acp not found on PATH`**
Karya starts Codex and Claude Code through `npx`. Install [Node.js](https://nodejs.org), then try again.

**An agent CLI does not answer, or asks to sign in**
Run that CLI by itself once and sign in, for example `codex login`. Then start Karya again.

**A new model is missing from the list**
Open `/models` and choose **Reload models**. Karya updates the list once a day by itself.

## While you work

**How do I stop it?**
Press `esc`.

**It changed something I did not want**
`/rewind` undoes your last prompt and restores the files that Karya's edit tools changed. Those files also lose edits you made by hand since then. It does not undo shell commands, and it does not work while an agent CLI such as Codex runs the session. Use Git for those.

**I closed the terminal. Is my work gone?**
No. Run `karya continue` in the same folder.

**It asks too often, or I want it to only plan**
`shift+tab` switches the mode: Default asks first, Plan is read only, Bypass never asks.

**What does `harness off` mean?**
An agent CLI runs this session with its own tools. Nothing is broken.

**My project's MCP servers do not start**
Run `/mcp trust` once in that project.

## Still stuck?

Look at the end of `.karya/karyad.log` in your project: errors are written there. Then search the [issues](https://github.com/muthuishere/karya/issues), or open one with the output of `karya doctor`. Remove anything private first.

# hyprghost

A hidden Hyprland desktop for AI agents. Claude Code, Codex, opencode or any agent
that can run a command gets its own screen, keyboard, pointer and clipboard. You
keep working; it never takes your focus.

```sh
hyprghost open
hyprghost run kitty
hyprghost wait kitty
hyprghost type "echo hello"
hyprghost key Return
hyprghost shot          # prints the path of a PNG
hyprghost show          # watch what it is doing; again to hide it
hyprghost close
```

It is one static binary, with a command line and an MCP server inside. Images work
in the clipboard: `hyprghost copy --file a.png`, `hyprghost paste`.

## Install

You need Hyprland 0.55 or later with a Lua config (tested on 0.57.2), `grim`,
`wtype` and `wl-clipboard`.

```sh
# Arch: sudo pacman -S grim wtype wl-clipboard     Fedora: sudo dnf install grim wtype wl-clipboard
curl -fL --create-dirs -o ~/.local/bin/hyprghost \
  "https://github.com/Kedap/hyprghost/releases/latest/download/hyprghost-linux-$(uname -m | sed 's/x86_64/amd64/; s/aarch64/arm64/')"
chmod +x ~/.local/bin/hyprghost
```

Or, with Go: `go install github.com/Kedap/hyprghost@latest`.

## Connect your agent

Use the skill, the MCP server or both.

**Skill** (the agent runs the commands itself):

```sh
npx skills add Kedap/hyprghost
```

**MCP**. Each client gets its own desktop, which closes when the client does.

```sh
claude mcp add -s user hyprghost -- hyprghost mcp     # Claude Code
codex mcp add hyprghost -- hyprghost mcp              # Codex
```

opencode, in `opencode.json`:

```json
{ "mcp": { "hyprghost": { "type": "local", "command": ["hyprghost", "mcp"] } } }
```

## With hyprcu

[hyprcu](https://github.com/iamanishx/hyprcu) is an MCP server that reads
interfaces as text through the accessibility tree and clicks elements by name. It
works on whatever Hyprland it finds, so it can live inside the hidden desktop:

```sh
uv tool install --python /usr/bin/python3 'hyprcu[a11y] @ git+https://github.com/iamanishx/hyprcu'
claude mcp add -s user hyprcu -- env HYPRGHOST=hyprcu hyprghost exec --open --legacy-dispatch hyprcu serve
```

`--legacy-dispatch` translates the old `hyprctl dispatch` syntax that hyprcu 0.1.0
uses, which Hyprland rejects with a Lua config. This desktop stays open until
`HYPRGHOST=hyprcu hyprghost close`.

## How it works

`open` asks your Hyprland to start another Hyprland in a hidden special workspace
that keeps rendering, with its own D-Bus. Screenshots come from `grim`, keys from
`wtype`, and clicks from the compositor's own virtual pointer protocol: no root, no
uinput, no daemon.

## Sharing your clipboard

The hidden desktop has its own clipboard. To copy and paste between it and yours, by
hand, show it with `hyprghost show --clipboard`: text and images cross both ways until
you hide it. What your password manager marks as a password does not cross. The rest
does, and the agent can read it: what you copied last stays inside after hiding.

## It is not a sandbox

Programs inside run as you, with your files, network and accounts. The hidden
desktop keeps an agent out of your way; it does not contain a hostile one.

- Programs that already run in your session may open their window there. Give
  browsers a separate profile.
- Programs that only support X11 do not open.

## Development

`go test ./...` opens real hidden desktops, so run it inside Hyprland. Elsewhere
those tests are skipped. The mouse test also needs `rofi`.

MIT license.

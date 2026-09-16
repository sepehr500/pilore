# README gif. Renders the real TUI against the synthetic corpus written by
# `go test ./internal/tui/ -run DemoCorpus`. Regenerate with `make demo`.
Output assets/demo.gif

Require pilore

Set Shell bash
Set FontFamily "JetBrainsMono Nerd Font"
Set FontSize 15
Set Width 1640
Set Height 760
Set Padding 16
Set Framerate 30
Set PlaybackSpeed 1.0
Set TypingSpeed 60ms
Set Theme { "name": "pilore", "background": "#1e1e1e", "foreground": "#f5efe0", "cursor": "#e5a50a", "selection": "#33312c", "black": "#1e1e1e", "red": "#d9534f", "green": "#4a9e8f", "yellow": "#e5a50a", "blue": "#7aa2c8", "magenta": "#b48ead", "cyan": "#4a9e8f", "white": "#b8b2a4", "brightBlack": "#6e6a60", "brightRed": "#e06c75", "brightGreen": "#5fb8a5", "brightYellow": "#f0c050", "brightBlue": "#8fb6dc", "brightMagenta": "#c8a2c8", "brightCyan": "#6fd0bd", "brightWhite": "#f5efe0" }

Hide
Type "export XDG_CONFIG_HOME=$PILORE_DEMO/config XDG_DATA_HOME=$PILORE_DEMO/data" Enter
Type "clear" Enter
Show

Type "pilore" Sleep 500ms Enter
Sleep 2.5s

# Browse: the list is ranked by how much each session mattered.
Down Sleep 600ms Down Sleep 600ms Down Sleep 1.2s
Up Sleep 500ms Up Sleep 500ms Up Sleep 800ms

# Drill down: type a phrase, results narrow live, hits show who said it.
Type "broke the test" Sleep 1.8s
Down Sleep 900ms
Tab Sleep 900ms Tab Sleep 1.4s

# Clear and group by project.
Escape Sleep 700ms
Ctrl+G Sleep 1.6s
Down Sleep 600ms Down Sleep 1.2s
Ctrl+G Sleep 800ms

# Show the one-shots too, then hide them again.
Ctrl+N Sleep 1.4s Ctrl+N Sleep 900ms

Ctrl+C
Sleep 400ms

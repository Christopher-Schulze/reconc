# Recorded by scripts/build/record-demo.sh. Everything on screen is the real
# output of `reconc demo --pace`.
Output reconc-demo.gif

Require reconc

Set Shell bash
Set FontFamily "JetBrainsMono Nerd Font"
Set FontSize 32
Set LineHeight 1.2
Set LetterSpacing 0
Set Width 1600
Set Height 1360
Set Padding 56
Set Framerate 25
Set TypingSpeed 90ms
Set CursorBlink false
Set Theme { "name": "Reconc", "black": "#000000", "red": "#f2ede4", "green": "#7fc98f", "yellow": "#f5a623", "blue": "#f2ede4", "magenta": "#f2ede4", "cyan": "#f2ede4", "white": "#f2ede4", "brightBlack": "#8f8b84", "brightRed": "#f2ede4", "brightGreen": "#7fc98f", "brightYellow": "#f5a623", "brightBlue": "#f2ede4", "brightMagenta": "#f2ede4", "brightCyan": "#f2ede4", "brightWhite": "#ffffff", "background": "#000000", "foreground": "#f2ede4", "selection": "#333333", "cursor": "#f5a623" }

Hide
Type "PS1='\[\e[2m\]$\[\e[0m\] '; clear"
Enter
Sleep 500ms
Show
Type "reconc demo --pace"
Sleep 700ms
Enter
Wait+Screen@60s /Try it in your repository/
Sleep 4s

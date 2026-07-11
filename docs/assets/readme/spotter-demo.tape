Output docs/assets/readme/spotter-demo.gif

Set Shell bash
Set FontSize 18
Set Width 1200
Set Height 780
Set Theme "Dracula"
Set Padding 16
Set Margin 20
Set MarginFill "#0b1020"
Set WindowBar Colorful
Set BorderRadius 8
Set TypingSpeed 30ms
Set CursorBlink false
Env DATABASE_URL "postgres:///spotter_dev?host=/tmp"

Hide
Type "clear"
Enter
Show

Type "# 1. one evidence blob in, one deterministic bucket + confidence out"
Sleep 700ms
Enter
Sleep 400ms

Type "cat scripts/demo/evidence.json"
Sleep 300ms
Enter
Sleep 1600ms

Type "./bin/spotter-cli classify < scripts/demo/evidence.json"
Sleep 300ms
Enter
Sleep 2400ms

Type "clear"
Sleep 200ms
Enter

Type "# 2. the same classifier over a rolling window: the daily failure taxonomy"
Sleep 700ms
Enter
Sleep 400ms

Type "./bin/spotter-cli digest --since 24h"
Sleep 300ms
Enter
Sleep 3400ms

Screenshot docs/assets/readme/spotter-demo.png

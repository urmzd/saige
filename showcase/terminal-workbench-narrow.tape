Set Shell "bash"
Set FontSize 14
Set FontFamily "Menlo"
Set Width 555
Set Height 490
Set Padding 18
Set Theme "Builtin Light"
Set TypingSpeed 5ms

Hide
Type "PS1='$ '; cd $SAIGE_WORKBENCH_FIXTURE; clear"
Enter
Sleep 500ms
Show
Type "$SAIGE_WORKBENCH_BEFORE | head -14"
Enter
Sleep 1400ms
Screenshot "showcase/terminal-workbench/before-narrow.png"
Sleep 500ms

Hide
Type "clear"
Enter
Show
Type "$SAIGE_WORKBENCH_AFTER"
Enter
Sleep 1600ms
Type "/evals"
Sleep 400ms
Screenshot "showcase/terminal-workbench/after-narrow.png"
Sleep 500ms
Ctrl+C
Type "/evals validate missing-suite.json"
Enter
Sleep 800ms
Screenshot "showcase/terminal-workbench/eval-error.png"
Sleep 500ms

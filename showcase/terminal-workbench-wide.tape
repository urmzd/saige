Set Shell "bash"
Set FontSize 14
Set FontFamily "Menlo"
Set Width 960
Set Height 565
Set Padding 18
Set Theme "Molokai"
Set TypingSpeed 5ms

Hide
Type "PS1='$ '; cd $SAIGE_WORKBENCH_FIXTURE; clear"
Enter
Sleep 500ms
Show
Type "$SAIGE_WORKBENCH_BEFORE | head -20"
Enter
Sleep 1400ms
Screenshot "showcase/terminal-workbench/before-wide.png"
Sleep 500ms

Hide
Type "clear"
Enter
Show
Type "$SAIGE_WORKBENCH_AFTER"
Enter
Sleep 6500ms
Screenshot "showcase/terminal-workbench/start.png"
Sleep 500ms
Type "/evals run --dr"
Sleep 400ms
Screenshot "showcase/terminal-workbench/flags.png"
Sleep 500ms
Ctrl+C
Type "/evals validate eval-preview"
Enter
Sleep 900ms
Type "/evals run --manifest eval-preview/saige.eval.json --dry-run --api-base http://127.0.0.1:9 --api-key preview-placeholder"
Enter
Sleep 1400ms
Screenshot "showcase/terminal-workbench/eval-plan.png"
Sleep 500ms

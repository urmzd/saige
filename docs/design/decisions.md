# Humagen SDK design decisions

| Date | Variant | Source | State |
| --- | --- | --- | --- |
| 2026-12-04 | Quickstart and field robot | [Docs](../README.md), [mascot](../assets/saige-mascot.webp), [offline example](https://github.com/urmzd/humagen-sdk/tree/main/examples/quickstart/offline) | Pending review |
| 2026-12-08 | Humagen SDK public name | [Docs](../README.md) | Proposed |
| 2026-12-08 | Terminal workbench | [Command menu](../../agent/tui/commands.go), [wide tape](../../showcase/terminal-workbench-wide.tape), [narrow tape](../../showcase/terminal-workbench-narrow.tape) | Chosen |

Use the shared portfolio typography and green accent. Show a reproducible workflow with its outcome. Put common tasks next to the quickstart so readers can find the right guide. Style the field robot as a small documentation illustration. Use the existing mark in site navigation.

Regenerate the terminal capture from the repository root with `sh showcase/record-tool-call.sh`.

Open the workbench on bare `saige` in a terminal. Follow the Antigravity pattern for slash discovery and keep command-line flags available for scripts. Each skill describes a workflow. The operator runs direct commands from the session or shell.

To replay the terminal captures, set `SAIGE_WORKBENCH_BEFORE` and `SAIGE_WORKBENCH_AFTER` to the baseline and current binaries. Set `SAIGE_WORKBENCH_FIXTURE` to a temporary directory. Use the current binary to run `evals init` in its `eval-preview` subdirectory. Run each tape with VHS from the repository root.

## Mascot prompt

Built-in ImageGen produced the transparent raster. The WebP is the documentation asset.

A single original mascot illustration for Saige, an open source Go SDK for building agent harnesses. Create a small endearing field robot inspired by an old precision laboratory instrument, photographed as a designer vinyl miniature. A rounded-square graphite chassis set into one moss-green U-shaped support frame integrated tightly around its body, clearly readable as one compact silhouette. Two modest warm ivory dots on a recessed charcoal faceplate give it an attentive expression. Two very short sturdy graphite feet. Reserved, practical character with a slight forward lean. Three-quarter front view, almost symmetrical, soft studio lighting, matte painted aluminum with fine texture; a gentle warm ivory accent and deep sage green, no gradients printed on the physical surface. Strong enough silhouette for use at 110 to 180 px in both white and charcoal developer documentation. Center the full character, fill about 78 percent of a square image, ample transparent margin. The background is truly transparent alpha. No backdrop, ground plane, floating objects, shadow outside the silhouette, lettering, existing logos, glyphs, scenery, accessories, sparks, cables, glows, or characters other than this one mascot.

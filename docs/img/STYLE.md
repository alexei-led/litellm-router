# SVG style

Use plain SVG without scripts, external fonts, images or links. Include `role="img"`, a title and a description. Explain the full diagram in `<desc>`. Give each Markdown image a short alternative text.

Use a white card with rounded corners. Keep text at least 12 px at the native size. Use labels or shapes as well as color.

## Palette

| Role               | Stroke    | Fill      | Use for                                  |
| ------------------ | --------- | --------- | ---------------------------------------- |
| Router (our parts) | `#0B6E6E` | `#E6F4F4` | Go sidecar, adapter, catalog             |
| LiteLLM            | `#1D4ED8` | `#E8EFFD` | LiteLLM process, its config              |
| External           | `#B45309` | `#FEF3E2` | Providers, classifiers, clients, gateway |
| Store              | `#475467` | `#F2F4F7` | Redis, Postgres, files                   |
| Fault              | `#B42318` | `#FDECEA` | Errors, open breaker, failed checks      |
| Success            | `#067647` | `#ECFDF3` | Verified outcome, passed check           |
| Ink (text)         | `#182230` |           | Labels                                   |
| Muted (notes)      | `#475467` |           | Notes, file references                   |
| Line (arrows)      | `#344054` |           | Connectors                               |
| Card               | `#D0D5DD` | `#FFFFFF` | Background card                          |

## Type

- Font stack: `system-ui, -apple-system, "Segoe UI", Roboto, Helvetica, Arial, sans-serif`.
- Labels 15 px, weight 600 for box titles. Notes 13 px. Code names 12–13 px in
  `ui-monospace, SFMono-Regular, Menlo, Consolas, monospace`.

## Shapes and lines

| Element            | Shape                                                        |
| ------------------ | ------------------------------------------------------------ |
| Component          | Rectangle, `rx="8"`, stroke 1.5 px                           |
| External component | Rectangle, `rx="8"`, dashed stroke `6 4`                     |
| Store              | Cylinder (ellipse top on a rectangle)                        |
| Group (pod, host)  | Rectangle, `rx="12"`, stroke 1 px, dashed `3 3`, no fill     |
| Step number        | Circle, radius 11, filled with the role stroke, white number |
| Main path          | Line 2 px, colour Line, one arrowhead marker                 |
| Side path          | Line 1.5 px, dashed `5 4`                                    |

Use one arrowhead `<marker id="arrow">` per file. Name CSS classes after roles: `.router`, `.litellm`, `.ext`,
`.store`, `.fault`, `.ok`, `.t` (label), `.n` (note), `.m` (mono).

## Motion

Use motion only for sequences. The static frame must show every step. Highlight one step at a time with CSS `@keyframes` inside `@media (prefers-reduced-motion: no-preference)`. Do not use SMIL. The media query cannot stop it.

## Checks

Run these commands from the repository root before you commit an SVG:

```sh
for f in docs/img/*.svg docs/img/guide/*.svg; do xmllint --noout "$f"; done
grep -L '<desc' docs/img/*.svg docs/img/guide/*.svg     # must print nothing
rsvg-convert -w 1200 docs/img/architecture.svg -o /tmp/architecture.png
```

Examine the PNG for overlaps and clipped text on light and dark backgrounds.

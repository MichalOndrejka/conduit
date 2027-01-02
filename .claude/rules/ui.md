---
paths:
  - "internal/web/**"
  - "tailwind.config.js"
---

# Web UI

Pages are Go templates in `internal/web/templates`, on top of `base.html`.
There is no JavaScript framework or bundler; don't add one.

## Conventions

- Reuse what exists before writing markup: `showToast` and the `tip` template
  in `base.html`, `.tabs` / `.tab` / `.tab-panel` and the `.viz` colors in
  `input.css`, the SVG charts in `charts.go`.
- A choice that swaps the inputs below it is a row of browser-style tabs, not
  radios or cards. Tab labels are Title Case, and a sub-tab doesn't repeat its
  parent's name.
- Explanations go in an info tooltip, `{{template "tip" "text"}}`, not in text
  on the page. Labels, statuses, errors and what to do next stay visible.
- Pages with metrics lead with charts. A table is only the exact-number twin.
- Dark is the default palette, and templates don't use `dark:` variants. Light
  mode remaps the same classes under `html:not(.dark)` in `input.css`, so a
  color class new to the templates usually needs a remap there.
- Tailwind scans only the templates. A class that appears only in a `.go` file
  isn't generated.
- Show users the message from `internal/usermsg`, not a raw error.
- Every page handles its empty, loading and error states, and long names.

## Accessibility (WCAG 2.2 AA)

- Use `<button>` for actions and `<a>` for navigation. No clickable `<div>`.
- Every input has a `<label>` or `aria-label`; every icon-only button has an
  `aria-label`.
- Everything works from the keyboard with a visible focus style. Never remove
  an outline without replacing it.
- Text contrast is at least 4.5:1 in both themes, and color is never the only
  signal.
- Content that updates by itself uses `aria-live="polite"`. Non-essential
  motion respects `prefers-reduced-motion`.

## Security

- Let `html/template` do the escaping. Use `template.HTML` only for markup
  built here, with every dynamic part escaped.
- In JavaScript, set data with `textContent`. If you must use `innerHTML`,
  escape every value first (`escapeHtml` in `map.html`).
- A request that changes something is a POST, never a GET: `LocalOnly`
  (`localonly.go`) blocks cross-site POSTs only. A destructive one asks for
  confirmation first.
- Never send a stored secret back to the browser.

## Check it in a browser

Tests don't see layout. After a visible change, run `npm run build:css`, then
look at the page. Use a throwaway data folder, port and Qdrant, never the
user's own:

```
docker run -d --rm --name conduit-ui-check -p 127.0.0.1:6339:6333 qdrant/qdrant:v1.13.6
CONDUIT_DATA_DIR=<empty temp folder> QDRANT_URL=http://127.0.0.1:6339 PORT=8019 go run ./cmd/conduit
```

(That is bash; in PowerShell set each with `$env:NAME = "value"` first.)

Check the changed page in dark and light, at desktop width and about 375 px,
with the keyboard, and with no errors in the browser console. Then stop the app
and the container you started. If you have no browser, say the page wasn't
checked visually.

# Dashboard dependencies

The dashboard ships as static files embedded in the Go binary. Every
package below is reviewed for what it replaces and what it adds to the
download. The service itself uses only the Go standard library.

Sizes were measured with a production build that puts each package in its
own chunk (`vite build`, minified, gzip as reported by Vite). They are what
a browser downloads on the first visit; after that the files are cached,
because their names carry a content hash.

## Shipped to the browser

| Package | Why it is here | Instead of | Minified | Gzip |
| --- | --- | --- | ---: | ---: |
| `react`, `react-dom` 19 | Renders the dashboard. | Hand-written DOM updates, which would be larger and harder to test for a page with forms, dialogs and live updates. | 218 kB | 68 kB |
| `@base-ui/react` | The accessible parts YADS builds on: dialog focus trapping, switches, selects, with keyboard and screen-reader support (the end-to-end tests run axe on every page). Includes the small positioning and state helpers it imports. | Writing and testing focus traps and ARIA patterns by hand. | 78 kB | 26 kB |
| `tailwind-variants` | YADS components describe their sizes and appearances with it. | Long hand-written class switches in every component. | 40 kB | 13 kB |
| `tailwind-merge` | Lets a caller's `className` override a YADS default without both classes fighting. | Order-dependent class strings that break silently. | 30 kB | 9 kB |
| `lucide-react` | The icons. Only the icons the dashboard imports (about 35) are bundled. | An icon font, which ships every glyph. | 13 kB | 5 kB |
| `clsx` | Joins conditional class names (YADS `cn` helper). | A local one-liner; kept because YADS expects it. | 0.4 kB | 0.2 kB |
| Dashboard code | `web/src` plus the YADS components it uses. | | 51 kB | 15 kB |
| Styles | Tailwind output for the classes in use, plus YADS tokens. | | 122 kB | 20 kB |

Total JavaScript: about 432 kB minified, 137 kB gzip. Styles: 20 kB gzip.

### Fonts

| Package | Why | Download |
| --- | --- | --- |
| `@fontsource/inter` | The YADS text face, served from the binary, so the page loads nothing from other sites (the Content Security Policy allows only `'self'`). | About 24 kB per weight (400, 600, 700) for Latin text, as WOFF2. Other scripts load only when a page uses them. |
| `@fontsource-variable/geist-mono` | The YADS monospace face, for hostnames, IDs and URLs. | About 23 kB for Latin text, one variable file. |

## Used only to build and test

None of these reach the image or the browser.

| Package | Use |
| --- | --- |
| `vite`, `@vitejs/plugin-react` | Build and dev server. |
| `tailwindcss`, `@tailwindcss/vite` | Generates the stylesheet from the classes in use. |
| `typescript`, `@types/*` | Type checking (`tsc --noEmit` runs before every build). |
| `vitest`, `jsdom`, `@testing-library/react`, `@testing-library/user-event` | Component tests. |
| `@playwright/test`, `@axe-core/playwright` | End-to-end tests against the real service, with accessibility checks. |
| `prettier` | Formatting, checked in CI. |

## Checking the numbers again

From `web/`, build with one chunk per package and read Vite's size report:

```sh
pnpm install --frozen-lockfile
pnpm exec vite build --outDir /tmp/pct-measure --emptyOutDir
```

The normal build already splits React into its own chunk. To see every
package separately, add one `codeSplitting.groups` entry per package in a
copy of `vite.config.ts`, as in the `react` group already there.

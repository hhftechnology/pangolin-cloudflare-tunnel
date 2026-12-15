# Yet Another Design System

Unmodified registry sources from [Nathan Sanders' YADS at f921bb14](https://github.com/nathan-sanders/yet-another-design-system/tree/f921bb14cc083980e1c6474af7c770809915e3ac). The MIT license is included here and in the production assets.

Registry entries are theme, button, badge, input, field, checkbox, dialog, select, switch, banner, accordion, alert dialog, link, metric (and its trend badge), segmented control, skeleton, toast, nav (SideNav and MobileNav), app shell, top bar, panel, table, and tree list plus their runtime dependencies. Files preserve the upstream src directory structure. Update from the upstream registry as a unit. Keep the token layer untouched. The dashboard selects the documented Stone neutral ramp, soft radius and Blue primary using HTML data attributes.

## Dashboard conventions

- The desktop rail, mobile sheet, page header, and content frame come from
  the pinned `SideNav`, `MobileNav`, `TopBar`, and `AppShell`. Give both
  navigation variants the same route list. The expanded rail and the mobile
  sheet use text labels; the collapsed 56 px rail uses the upstream
  icon-only pattern with accessible names and tooltips.
- Use the component's selected and focus states, size, spacings, and
  transitions. Do not draw a second active indicator, focus ring, rail
  animation, or phone breakpoint. Keep navigation colors in the navigation
  tier and data-series colors in the data-visualization tier.
- Prefer `Text`, `Heading`, and `Icon` over custom sizes or tracking; use
  `Metric`, `SegmentedControl`, `Skeleton`, and `Accordion` for their
  matching patterns. Use field descriptions for examples, not placeholders.
  Keep any layout spacing the application owns on the 4 px grid.
- Keep the page shell visible during navigation. Use the native fast duration
  and standard easing for short content motion, and omit it for reduced motion.
  Use `Skeleton.Text` and shape-matched `Skeleton` blocks for first loads.
  Keep existing content visible while refreshing the same view.
- Use the native `Panel` for non-modal context beside a page (the Activity
  preview); leave transactional editing and destructive confirmation in
  `Dialog` and `AlertDialog`. Panel pushes the page aside at desktop widths
  and stacks beneath it on phones.
- Browser checks exercise all five tabs in both themes and on desktop and
  mobile, plus the rail's 224/56 px transition and the theme's reduced-motion
  handling. Capture evidence locally only; CI runs functional tests.
- Use `Table` in children mode inside the shared `TableFrame` for the
  hostname list and the Traffic interval data, and `TreeList` for the Traffic
  scopes. Upstream `Table` and `TreeList` rely on unchecked index access, so
  `tsconfig.yads.json` type-checks them and their
  dependencies with the registry's own index rule, and the dashboard keeps
  `noUncheckedIndexedAccess`. `pnpm run build` runs `tsc -b` for both.
- Use `Checkbox`, not `Switch`, for options that a Save button commits, and
  put a numeric field's default in its description.
- Existing exceptions are deliberate: the publication meter is the native
  `<meter>` that YADS leaves unwrapped for values with no task, in the first
  categorical data color; the Traffic SVG follows the approved
  no-chart-library plan, with the first two categorical colors; and the
  browser tests set aside axe's label-content-name-mismatch on treeitems
  only, because `TreeList` names each row by its label while the treeitem
  also holds its rates, badge and open child rows. Every other rule still
  runs. The interval table is visible on demand, including to keyboard and
  touch users.

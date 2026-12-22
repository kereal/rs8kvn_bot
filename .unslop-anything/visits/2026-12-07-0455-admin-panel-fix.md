Dr. Unslopovich's diagnosis — follow-up on the critical fixes

Verdict: The criticals that blocked the panel are fixed: no body-wide horizontal scroll, sorting and audit rows work from the keyboard, every filter control has a name, the modal is labelled, and a cancelled broadcast no longer claims delivery. The panel is now an "Outpatient" job — remaining work is Noticeable-grade.

Stack: Svelte 5 + Vite + hand-written CSS → Go admin API; web app, light/dark.

Reviewed: same running harness (`tools/adminserve -empty -demo`), headless Chromium. After-build matrix at 375, 640, 768, 1280, 1920 px, light; keyboard traversal; modal a11y; broadcast detail copy.

Score: 14/24 Admitted
Task path 2 · Truth 3 · Native fit 2 · States 3 · Access 2 · Specificity 2

Performance: Not profiled. Static leads from the earlier visit stand: unbounded catalogues and the node-binding N+1 modal (`admin/src/views/Nodes.svelte:267-304`) were not touched this pass.

Fixed (criticals from 2026-12-07-0405)

- Body-wide horizontal overflow — `admin/src/app.css:63-73,121-131` (`min-width: 0` on `.sidebar`/`.main`) and `admin/src/app.css:202-206` (`.panel:has(table) { overflow-x: auto }`). DOM probe now reports `pageOverflow = 0`, `clipped = 0` on plans/nodes/orders/subscriptions/sync-queue/audit/broadcasts/overview at 375, 640, 768, 1280, 1920. Wide tables scroll inside their own panel; mobile nav scrolls locally.
- Keyboard-inaccessible sorting — new `admin/src/lib/SortableTh.svelte` renders a `<button>` inside `th` with `aria-sort`; wired into Plans, Nodes, Invites, Orders, Subscriptions. DOM probe `clickableNonControls = 0` (was 22). Verified: focus header, Tab, Enter sorts, `aria-sort` flips.
- Mouse-only audit row — `admin/src/views/AuditLog.svelte:344-358` replaced the clickable `<tr>` with a disclosure button (`aria-expanded`). Verified: Tab to the row time button, Enter expands, `aria-expanded=true` and details row render.
- Unlabelled filter controls — added `aria-label` to GlobalSearch, Plans, Nodes, Products, Invites, Orders (search + two dates), Subscriptions. DOM probe `noName = 0` (was 9).
- Unnamed modal — `admin/src/lib/Modal.svelte` now gives `<dialog>` a unique `aria-labelledby` pointing at the visible title. Verified: dialog `aria-labelledby` resolves to an existing id.
- «Все получатели доставлены» on a cancelled broadcast — `admin/src/views/BroadcastDetail.svelte` now renders status-specific copy: cancelled → «Рассылка отменена — отчёта о доставке нет»; scheduled → not sent yet; running with no failures → in progress; only a real finished run without failures says «Все получатели доставлены». Verified on `#/broadcasts/4`.

Ask first (recorded, audited)

- record.js --check flags the 17 inline `th onclick={...}` handlers it previously captured: they were intentionally replaced by the `SortableTh` button wired through its `onsort` prop (same `sortBy` function). This is the accessibility fix the user asked for, not a dropped action; the wiring guard now records the new handlers. No link, field, route or file was lost (1/1 links, 39/39 fields, 11/11 ids, 11/11 files).

Worth keeping

- Confirmations on destructive actions, per-status read-only banners, separate loading/empty/error states, and the light/dark token system were untouched and still hold.

Not checked

- Performance not profiled.
- Contrast fails (light-theme `--muted`, 17 hits across 5 screens) are still present — Noticeable, not part of this pass.
- No screen-reader run; accessible names/order inferred from keyboard traversal + DOM probe.
- Firefox/Safari and real production data volume not tested; detail screens at narrow widths not re-tested.
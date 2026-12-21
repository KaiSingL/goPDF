# GoPDF UI Chrome Rationale

This document records the chrome architecture established in the Issue 11
coherence pass (`feat/ui-polish`), the rules governing placement and
cross-surface consistency, the alternatives rejected during design, and
where future actions should slot in.

## 1. Chrome Model

GoPDF is a tabbed, keyboard-driven PDF reader. Every chrome surface has one
clear job so controls never compete or contradict each other:

| Surface | Job | Visibility |
| --- | --- | --- |
| Title bar / System menu bar | Complete canonical catalog of all commands (`File`, `Edit`, `View`, `Go`, `Tools`, `Help`, plus macOS App/Window roles) with shortcuts, check/radio marks, and honest disabled states. | Always (Windows inline title band; macOS system menu bar). |
| Tab strip | Open document switcher, dirty indicator (`•`), and `+` launcher tab button. | Always (merged with traffic lights on macOS). |
| Main toolbar | High-frequency reading and document controls only. Compact enough to stay flat at the 800-DIP minimum window width without overflowing. | Open document tabs only (hidden on empty/launcher states). |
| Contextual annotation bar | Annotation tools, Undo/Redo, active-tool guidance hint, and `Done` dismissal. | Open document tabs when `ShowAnnotBar` is on or an annotation tool is armed (only when `Tab.CanAnnotate()`). |
| Left sidebar | Document structure: `Thumbnails` and `Outline`. | Open document tabs when `ShowSidebar` is on. |
| Right utility panel | Contextual document utilities, one mode at a time: `Find` (in-document search) and `OCR text` (the recognized text of the current page, with Copy). Each mode has a bold header and a close button; opening one closes the other, and the departing panel glides out as itself. | Open document tabs when toggled. |
| Status bar | Truthful live state on the left, resolved view readout (`FitMode · Zoom% · Rotate°`) in the center, and the 3-mode theme slider on the right. | Always (empty/launcher states show `GoPDF`, any notice, and the theme slider). |
| Command palette (`Ctrl+K` / `⌘K`) | Context-aware, fuzzy-searchable mirror of every menu command (with shortcut hints), plus page jumps, outline headings, and recent documents. | On demand (modal). |
| Launcher (empty / New Tab) | Drop target, primary `Open PDF…` button, honest shortcut hint, and wrapped recent-document cards (up to 4 per row). | No tabs or launcher tab. |

## 2. Grouping, Ordering, and Consistency Rules

### Toolbar flow (left to right)

The main toolbar follows the reader's mental model in 5 zones:

1. **Sidebar** (far left, spatially aligned above the left sidebar):
   `[Toggle sidebar]`
2. **Navigation** (all movement together, never split by zoom):
   `[Back ←] [Forward →] [Previous page ‹] [n / N] [Next page ›]`
   History uses full arrows (`←` `→`); page turns use chevrons (`‹` `›`) so
   the two pairs are never visually confused.
3. **View scale**:
   `[Zoom out -] [100% ▾] [Zoom in +] [Fit Width] [Fit Page]`
   The percentage button opens a preset/fit menu (`Actual Size (100%)`,
   `50%` through `300%`, `Fit Width`, `Fit Page`). `Fit Width` and
   `Fit Page` remain direct one-click icon toggles.
4. **Edit / Save** (right side, permission-gated on `Tab.CanEditDocument()`):
   `[Annotate] [Save]`
   `Annotate` toggles the contextual annotation bar (shown when
   `Tab.CanAnnotate()`); `Save` shows whenever `Tab.CanEditDocument()`
   (`CanAnnotate() || CanOrganizePages()`) and stays reachable even after
   the annotation bar is dismissed.
5. **Document actions** (flush right):
   `[Search] [Print] [More ⋯]`
   `More` holds secondary document actions (`Rotate Clockwise`,
   `Rotate Counterclockwise`, `Presentation`, `OCR Current Page`, `Pages` |
   `Save As…`, `Reload Document`, `Document Properties` |
   `Command Palette…`).

### Cross-surface consistency

- **Menu parity**: Windows inline menus (`titlebar.go`) and the macOS
  native menu bar (`menu.go`) expose the same six menus (`File`, `Edit`,
  `View`, `Go`, `Tools`, `Help`) with matching labels, order, and
  accelerators.
- **Canonical labels and order**:
  - `Actual Size (100%)` everywhere (toolbar zoom menu, View menu, palette).
  - Theme order is `Follow System`, `Light`, `Dark` everywhere (status bar
    slider, View > Theme submenu, Command Palette).
  - Shortcuts format through one helper (`shortcutLabel`): `Ctrl+S` /
    `Ctrl+Shift+H` / `Alt+Left` on Windows and Linux, `⌘S` / `⌘⇧H` /
    `⌥←` on macOS.
  - All primary shortcuts bind through `ui.Cmd` (never mixed `ui.Ctrl` and
    `ui.Cmd`).
- **Honest state affordances**:
  - **Active toggle state**: every toggle button on the toolbar uses
    `accentTint` background with `accentTintText` foreground (WCAG AA in
    both themes).
  - **Disabled vs hidden**:
    - Temporarily unavailable controls stay visible and disabled (Back/Forward
      on empty stack, Prev/Next on first/last page, Zoom out/in at 25%/400%,
      Undo/Redo on empty stack, Save when clean, Print when denied by
      document permissions, document menu items when no document is open).
    - Permission-ineligible editing chrome hides from the toolbar
      (`Annotate` when `!Tab.CanAnnotate()`; `Save` and the entire Edit/Save
      group when `!Tab.CanEditDocument()`, and the Thumbnails page-edit
      strip when neither `CanOrganizePages()` nor `CanExtractPages()`
      holds) while the status bar displays `Read-only` so the reason is
      visible.
  - **Truthful status**: no permanent `"Saved"` label. Left-side status
    priority is: (1) armed annotation tool hint, (2) dismissible
    `StatusNotice`, (3) `Unsaved changes` when `Tab.Dirty`, (4) `Read-only`
    when `!Tab.CanEditDocument()`, (5) quiet when clean.

## 3. Rejected Alternatives

1. **Keeping all 7 annotation and undo/redo buttons permanently in the main toolbar.**
   *Rejected*: Pushed the toolbar over 1,050 DIPs, causing `Search`, `Print`,
   and `More` to overflow into `>>` at 1000px and breaking completely at the
   800px minimum width. Most PDF sessions are reading-only; moving markup
   controls to a contextual bar keeps reading calm while giving annotators a
   dedicated bar with inline gesture hints.
2. **Keeping the 3-segment `Fit Width | Fit Page | Custom` control on the toolbar.**
   *Rejected*: Consumed ~220 DIPs and exposed `"Custom"` as a clickable
   button that did nothing visible. Replacing it with two compact fit icon
   toggles plus a `100% ▾` preset menu keeps one-click fit switching while
   reclaiming space and adding direct zoom stops (`50%` to `300%`).
3. **Adding an `Open` button to the document toolbar.**
   *Rejected*: Tabbed readers (Chrome, Edge, Firefox) keep file opening in
   the tab strip (`+`), `File > Open…`, `Ctrl+O`, and the launcher. Adding
   an Open button to the document bar adds clutter without improving speed.
4. **Moving `Save` inside the contextual annotation bar.**
   *Rejected*: Users frequently finish annotating, close the annotation bar,
   continue reading, and save later when noticing the tab's dirty dot (`•`).
   Keeping `Save` on the main toolbar next to `Annotate` keeps persistence
   one click away at all times.
5. **Putting annotation tools inside `Edit` instead of adding a `Tools` menu.**
   *Rejected*: On macOS, `Edit` is backed by standard text-editing roles
   (`Undo`/`Redo`/`Cut`/`Copy`/`Paste`/`Select All`). A dedicated `Tools`
   menu matches Apple Preview and Adobe Acrobat, keeps Windows and macOS
   menus symmetric, and gives future document/page tools an obvious home.
6. **Keeping a permanent `"Saved"` autosave indicator in the status bar.**
   *Rejected*: Once GoPDF gained PDF annotation editing, a permanent
   `"Saved"` text in the bottom-right corner directly contradicted unsaved
   PDF edits (`Tab.Dirty`) and risked users closing dirty tabs expecting
   auto-save.

## 4. Rule for Adding Future Controls (Including Issue 10: OCR)

Before adding a new control, classify it by **frequency** and **scope**:

- **Primary reading action** (used multiple times per document): main
  toolbar in its matching zone (Navigation, View scale, Edit/Save, or
  Document actions), PLUS menu bar and Command Palette. Must keep the main
  toolbar flat at 800 DIPs.
- **Secondary document or page tool** (used occasionally on a page or
  document, such as **OCR Current Page** from Issue 10):
  1. **Menu bar**: add to `Tools` (both `titleToolsMenu` in `titlebar.go`
     and `Tools` in `menu.go`), in the document-tools group between
     `Annotation Bar` and `Command Palette…`, disabled when `doc == nil`.
  2. **Toolbar**: add to the `More` menu (`toolbar.go`) in the top
     document-actions group alongside Rotate and Presentation. Do not add a
     permanent top-level icon button unless usage frequency justifies
     displacing the 800-DIP width budget.
  3. **Command Palette**: register under `Commands` in the `doc != nil`
     block of `palette.go`, with its shortcut formatted via `shortcutLabel`
     (if it has one).
  4. **Side-panel output** (such as recognized OCR text with a Copy
     action): reuse the **right utility panel slot** (`view.go`) as a
     mutually exclusive mode alongside `Find` (opening OCR closes Find and
     vice versa), with a matching bold header and `×` Close button. Never
     open a third simultaneous side column beside both sidebar and search.
- **Modal / app-level action** (updates, about, settings): `Help` or
  `View` menu and the bottom app-preferences section of Command Palette;
  never on the document toolbar.

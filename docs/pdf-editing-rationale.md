# GoPDF PDF Editing Rationale (Page Organization UI)

This document records the UX and architecture decisions for Issue 14
(`feat/pdf-editing`), which adds document-level PDF page organization on top
of GoPDF's headless editing facade (`internal/pdf/edit.go`), while keeping
`third_party/go-fitz` unmodified and honoring the chrome model in
`docs/ui-chrome-rationale.md`.

## 1. Where Page Editing Lives

Page organization is anchored in the **Thumbnails sidebar** and mirrored across
every canonical command surface:

| Surface | Role |
| --- | --- |
| Left sidebar (`Thumbnails`) | Primary workspace: compact 8-icon page action strip (fits inside the 280-DIP sidebar), single / Shift-range / Cmd+Ctrl-toggle multi-page selection with a live selection bar (`N pages selected` + `Clear`), and a right-click `ContextMenu` on every thumbnail row. |
| Menu bar (`Tools > Pages`) | Canonical menu catalog mirrored identically in Windows inline menus (`titlebar.go`) and macOS native menus (`menu.go`). |
| Main toolbar (`More > Pages`) | Direct mouse access even when the left sidebar is collapsed, without adding buttons to the 800-DIP main toolbar budget. |
| Command Palette (`Ctrl+K` / `Cmd+K`) | `Organize Pages` plus `Page: ...` commands (permission-gated), matching the `Annotate: ...` and `Theme: ...` prefix pattern. |

### Rejected placement alternatives

1. **Adding page-edit buttons directly to the main toolbar.**
   *Rejected*: The main toolbar sits near the 800-DIP minimum window width
   budget (`TestToolbarFlatAtMinWidth`). Page organization is an occasional
   structural task, not a per-page reading control; `docs/ui-chrome-rationale.md`
   Section 4 assigns secondary document/page tools to `Tools`, `More`, and the
   Command Palette, while the Thumbnails sidebar already provides the spatial
   context for page manipulation.
2. **A separate modal "Organize Pages" full-window mode or contextual page bar.**
   *Rejected*: A separate mode duplicates thumbnail rendering, hides the live
   page viewer, and adds a third mode alongside Reading and Presentation. Putting
   multi-select, the compact action strip, and right-click menus directly in the
   Thumbnails sidebar lets users inspect full-size pages side-by-side while
   organizing them.
3. **Drag-and-drop thumbnail reordering in this issue.**
   *Rejected for Issue 14*: Inside a virtualized `ui.List` of focusable
   `ButtonBase` rows, pointer drag-to-reorder competes with click/Shift/Cmd
   selection and wheel scrolling, and needs dedicated drop-indicator geometry.
   Shipping deterministic **Move Page Up** and **Move Page Down** (supporting
   single and multi-page selections, with selection preserved across repeated
   clicks) delivers keyboard-accessible, reliable reordering immediately;
   drag-to-reorder remains a clean follow-up.

## 2. Operations Shipped and Exact Semantics

All operations run through `internal/pdf` on the `Doc` worker goroutine using
only existing `third_party/go-fitz` Go bindings:

- **Rotate Page Clockwise (+90) / Counterclockwise (-90)** (`RotatePagesByAsync`):
  Modifies the PDF page's `/Rotate` dictionary entry (persisted on Save),
  distinct from view-only rotation (`Tab.Rotate`, `View > Rotate Clockwise`).
  Because `third_party/go-fitz` exposes only absolute `SetPageRotation` and no
  getter, `internal/pdf` probes each page's initial `/Rotate` once on its first
  relative rotation by rendering at 18 DPI before and after `SetPageRotation(p, 0)`
  and matching against `rotateRGBA(at0, r)` for `r in {0, 90, 180, 270}`, then
  caches the known rotation per page across subsequent edits. Works on
  encrypted PDFs, compressed object streams, inherited `/Pages` `/Rotate`, and
  blank non-square pages with zero temp files and zero fork changes (a blank
  square page is rotationally symmetric so all four angles are visually
  identical). Zero / 360-degree deltas are rejected with `ErrBadRotate` so a
  no-op never dirties the document.
- **Insert Blank Page Before / After** (`InsertBlankPageAsync`):
  Inserts a blank page matching the reference page's raw dimensions (`PageSize`,
  falling back to US Letter 612x792 pt). `Insert Blank Page After` inserts after
  the last selected page (or `CurPage`); `Insert Blank Page Before` inserts
  before the first selected page (`-1` inserts at document front). Selects and
  navigates to the newly inserted blank page.
- **Delete Page(s)** (`DeletePagesAsync`):
  Deletes one or more selected pages in descending index order (using
  `DeletePage` per index because MuPDF's `pdf_delete_page_range` is half-open
  `[start, end)`). Deleting every page in a document is forbidden in both UI and
  facade (`ErrDeleteAllPages`) because a 0-page PDF is invalid. Requires an
  explicit `ui.AlertDialogWith` confirmation (`Cancel` default, `Delete`
  destructive) naming the exact page(s) to be removed.
- **Import Pages from PDF** (`InspectPageCount` + `GraftPagesAsync`):
  Opens a native PDF file picker off the UI thread (through replaceable seam
  `pickImportPDF`), inspects the source file's page count without walking
  bounds/outlines, and opens the `Import Pages` modal (`OpenImportDialog`).
  Users can import all pages (blank or `"all"`) or a 1-based range expression
  (e.g. `"1-3, 5"`), inserted `After page N`, `Before page N`, or `At end`.
  Encrypted sources surface a clear status notice instead of opening a broken
  dialog.
- **Extract Pages to New PDF** (`ExtractPagesAsync`):
  Wraps `fitz.Document.ExtractPagesToFile` on the `lo` lane with atomic sibling
  temp + rename and a same-path guard (`ErrExtractSamePath`). Exports the
  selected page(s) to a chosen `.pdf` via `pickExtractDest` / `ExtractPagesTo`.
  Read-only with respect to the open document: does NOT mark `Tab.Dirty`.
- **Move Page(s) Up / Down** (`MovePagesAsync`):
  Wrap-only targeted reorder: extracts only the moved page(s) to a temporary
  PDF, grafts them at the destination index via `AppendPagesFromFile`, and
  deletes their original slots in descending order. The document never drops to
  zero pages, untouched pages are never rewritten, and rotated/annotated moved
  pages preserve their bounds and annotations across save/reopen. Selection
  follows the moved block so repeated clicks walk pages across the document.
  Identity moves return `ErrNoopMove` from the facade and are shared with UI
  disable guards through `pdf.IsNoopMove`, preventing no-op dirtying or
  UI/core drift. Mid-sequence failures after the graft step resync cached
  page state and surface `ErrResyncFailed`.

### Relationship to View Rotation

View rotation (`View > Rotate Clockwise` / `Counterclockwise`, `Cmd/Ctrl+]` and
`Cmd/Ctrl+[`, `Tab.Rotate`) is unchanged: it rotates only the reader's display
without setting `Tab.Dirty` or modifying the PDF. Document page rotation uses
explicit `"Rotate Page ..."` / `"Page: Rotate ..."` labels everywhere so the
two can never be confused.

## 3. Selection, State Coherence, and Cache Invalidation

When no explicit multi-selection is active (`Tab.PageSel.Selected` empty), page
commands implicitly target `Tab.CurPage`. Plain clicking a thumbnail selects
that page and navigates; `Shift+Click` selects an inclusive range from the
anchor; `Cmd/Ctrl+Click` toggles pages in/out of multi-selection; `Escape`
clears multi-selection (after palette, side panels, go-to, armed annotation
tool, and text selection). Right-clicking a thumbnail inside a multi-selection
acts on that multi-selection; right-clicking an unselected thumbnail targets
that page alone.

Every successful mutating page edit runs through one completion path
(`pageEditDone`) on the UI thread:

- `Tab.NumPages` and `Tab.Outline` refresh from `Doc.NumPages()` / `Doc.Outline()`
  (re-derived by the core's `resyncPages`).
- `Tab.CurPage` and `Tab.PageSel` update to the natural post-edit focus
  (inserted blank page, first imported page, moved block, clamped delete
  neighbor, or preserved selection on rotate).
- `Tab.Dirty` sets to `true`; Save and Save As (`save.go`) persist changes
  unchanged.
- `Tab.Reload()` clears `Tab.Cache`, bumps `ReloadGen`, and drops `Annot.Listed`;
  `clearTabThumbState` drops cached thumbnail `ui.Bitmap` entries (preventing
  stale dimensions or deleted indices) and resets expanded outline paths;
  `resetViewerPage` forces scroll realignment to the updated geometry.
- `Tab.SetIndex(nil)` drops the stale search index (matching the core's index
  drop); if the Find panel is open with a query, search re-runs automatically
  so hit page numbers stay truthful, otherwise search state resets cleanly.
- `Tab.ClearSelection()` clears page-space text selection; `Tab.OCR` resets to
  `OCREmpty` with an incremented generation counter to drop in-flight OCR jobs.
- `Tab.History` and `Tab.Future` clear on page-index shifts (insert, delete,
  import, move) and stay intact on in-place page rotation.
- `s.ShowGoTo` closes; `StartPresenting` clears `ShowDeletePagesConfirm` and
  `ShowImportPages` so modals never linger under presentation mode.

## 4. Undo/Redo Policy

GoPDF's `Ctrl+Z` / `Ctrl+Y` stack (`undo.go`) remains **annotation-only**, and
any structural page edit (insert, delete, import, move, rotate) **clears both
`Tab.Annot.Undo` and `Tab.Annot.Redo`** plus any open annotation context panel
or inline note/free-text editor.

*Why*: Deleting pages cannot be inverted in memory without writing deleted
pages to long-lived temp files and re-grafting them back (which renumbers PDF
objects and breaks link/outline destinations). Even non-destructive page edits
shift page indices or alter page-space coordinates under `/Rotate`, so
replaying an earlier annotation undo entry would target the wrong page or wrong
coordinates. Clearing the annotation stacks guarantees correctness, while the
destructive Delete confirmation dialog explains this explicitly and reminds
users that closing without saving still discards all unsaved changes.

## 5. Permission Gating and Single-Flight Safety

- `internal/pdf/password.go` exposes `CanEdit()` (`PermEdit`) and
  `CanAssemble()` (`PermAssemble`).
- `Tab.CanOrganizePages()` requires `Assemble || Edit` (matching ISO 32000-1
  Table 22). `Tab.CanExtractPages()` requires `Copy || Assemble || Edit`.
  `Tab.CanEditDocument()` is `CanAnnotate() || CanOrganizePages()`.
- Toolbar `Save` shows whenever `CanEditDocument()` is true (so a PDF that
  allows page assembly without annotations can still be saved); the status bar
  shows `Read-only` only when `!CanEditDocument()`.
- `Tab.PageEdit.Busy` and `Tab.Annot.mutating` enforce bidirectional
  single-flight serialization: two page mutations cannot interleave, page
  edits wait for in-flight annotation mutations, and all annotation creation,
  deletion, and Undo/Redo entry points plus extract picker hops check
  `!Tab.PageEdit.Busy`.
- Callbacks verify both `s.tabByID(tabID)` and `cur.Doc == doc`, dropping
  stale completions silently if the tab closed mid-operation; global UI
  flags (`StatusNotice`, `ShowGoTo`) and Find re-runs touch only `s.Active()`
  so background-tab completions never clobber the active tab or strand
  `Search.Running`.
- `pdf.ErrResyncFailed` resyncs `NumPages`/`Outline`, marks `Tab.Dirty = true`,
  reloads caches, and shows a clear status notice warning that the edit
  applied and the user should save and reopen (preventing blind duplicate
  retries).

## 6. External PDF Corpus Validation

To validate page organization beyond generated unit fixtures without
committing third-party PDFs to the repository, public open-source PDF corpora
were surveyed (qpdf `qpdf/qtest`, Apache-2.0; Open Preservation Foundation
`format-corpus/pdfCabinetOfHorrors`, CC0; Mozilla PDF.js `test/pdfs`,
Apache-2.0 for direct non-`.link` files; veraPDF `veraPDF-corpus`, CC-BY-4.0;
plus PDFium `testing/resources`, BSD-3; Apache PDFBox test resources,
Apache-2.0; Poppler test data, mixed license; KillerPDF Corpus, mixed; and
the PDF Association `pdf-corpora` index).

A 33-file license-clean sample (11 qpdf, 8 OPF, 8 PDF.js, 6 veraPDF) was
downloaded into a scratch directory under `/tmp` (not committed) and driven
through a 7-step edit pipeline in `internal/pdf` (`RotatePagesByAsync(+90)`,
`InsertBlankPageAsync`, `GraftPagesAsync`, `MovePagesAsync`,
`DeletePagesAsync`, `ExtractPagesAsync`, `Save`) followed by an independent
`pdf.Open` reopen oracle checking page count, swapped dimensions, extracted
page count, and preserved page-0 text:

- **PASS**: 31 / 31 openable non-empty files (including pre-rotated 180-degree
  annotated PDFs, 30-page outline/xref documents, inherited page attributes,
  AcroForms, CJK and Arabic fonts, Type3 streams, 1-byte xref repair, R=2/3
  owner-encrypted permission PDFs, and 6 PDF/A conformance files).
- **FAIL**: 0.
- **SKIP**: 2 expected skips (`opf/encryption_openpassword.pdf`, encrypted
  with a non-empty user open password; `pdfjs/GHOSTSCRIPT-698804-1-fuzzed.pdf`,
  intentionally fuzzed 0-page file).

## 7. Deferred Follow-ups

- Drag-and-drop thumbnail reordering with drop-target indicators.
- AcroForm field filling (`Fields` / `SetFieldValue` / `ResetField`).
- Redaction marking and application (`AddRedactAnnot` / `ApplyRedactions`).
- Document metadata editing (`SetMetadata`) and optional-content layer
  switching (`LayerConfigs` / `SelectLayerConfig`).

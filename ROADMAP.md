# goPDF — Roadmap (post-v2 status: ALL ISSUES SHIPPED)

> Status: the five tracked v2 issues below are implemented, reviewed
> and merged to master (as of the 438b566 session). Issues 8 and 9 (fit
> modes, in-app updates) shipped in 0.2.x; issue 10 (OCR) and issue 11
> (UI chrome coherence) merged as d771d83 and aca8ddb; issue 14 (PDF
> editing: page organization UI) merged as 6c3fcde. Deferred items
> listed per issue remain the only open work.

The v1.0 MVP is complete (see PLAN.md). This file tracks the remaining
features: the spec's v2.0 list plus the editing UX the vendored go-fitz
fork's PDF editing layer makes possible. `internal/pdf` (headless core)
and `internal/app` (MyGo UI, Windows-only builds) live behind the same
module; core work is testable on any platform, UI work is Windows-only.

## Working rules

- One branch per issue (`feat/<slug>`, cut from master). Merge into
  master only after: (1) all related headless tests pass
  (`CGO_ENABLED=1 go test ./internal/pdf/...` and the branch's own UI
  view tests), (2) `internal/app` + `main` cross-compile clean for
  `GOOS=windows` with mingw-w64 gcc, (3) any branch touching
  `internal/app` or `main` has `go test ./internal/app/` green on the
  Windows machine (cross-compile cannot run app tests; the macOS dev
  machine cannot either), and (4) an independent OpenCode
  review of the branch diff has been acted on.
- `internal/pdf` stays free of mygo imports, pure Go + go-fitz, and
  honors the one-`*fitz.Document`-per-goroutine rule.
- Releases are tags on master (`v*`), no release branch: the tag is
  the release point, and the tag push is the release. GitHub Actions
  builds the tagged commit and publishes the release with GoPDF.exe,
  the Setup installer and the update artifacts; the release stays a
  draft while the workflow runs and publishes only after every
  artifact is verified and uploaded, so a failed run cannot ship a
  half-attached release. The tag must equal mygo.json's version or
  the release build fails. ci.yml runs the gates on every push and PR on a
  Windows runner: the main module's build/vet/tests (internal/app and
  internal/print included, the Windows-only surfaces the macOS dev
  machine cannot compile) and the vendored fork's build/vet/test
  suite.
- The vendored fork (third_party/go-fitz) documents every new C helper
  as a numbered patch in its GOPDF_PATCHES.md.

## Issues

1. **Edit facade (core)** — `feat/pdf-edit-facade`. Wrap the fork's
   pdf_edit bindings in internal/pdf APIs (annotations, pages, save)
   with the render-thread worker model and reopen-oracle tests. This is
   the foundation of every editing feature below. Headless-testable.
2. **Password-protected PDFs (open + prompt)** — `feat/password-prompt`.
   internal/pdf: authenticate/permission surface. internal/app: modal
   password prompt on open (replaces the v1 hard error), retry loop,
   permission-aware UI (no annotate tools when `PermAnnotate` denied).
3. **Annotation creation UI** — `feat/annotate-tools`. Toolbar
   annotation modes (highlight, underline, strikeout, square, text
   note, ink), selection-to-highlight through the existing selection
   geometry, right-click delete on existing annots, save prompts (full
   or incremental). Depends on issue 1 (+2 for password docs).
   DEFERRED: ink annotations are out of scope for this branch (freehand
   stroke capture UI is a follow-up of its own).
4. **Presentation mode** — `feat/presentation-mode`. Fullscreen
   page-turner: one page at a time, dark chrome, click/arrows/keys to
   navigate, Esc exits, black background current page.
5. **CJK glyph fallback** — `feat/cjk-fallback`. The bundled MuPDF
   static libs ship without CJK fonts; non-embedded-font CJK PDFs miss
   glyphs. Investigate runtime fallback (system font loading via MuPDF)
   vs rebuilding bundled libs with the CJK font pack; document the
   chosen route in GOPDF_PATCHES.md.
6. **Annotation undo/redo** — `feat/undo-redo`. Per-tab inverse-op
   stacks over the annotation mutations (annotate.go's creators and
   delete): undo of a create deletes, undo of a delete re-creates the
   exact snapshot through a new wrap-only facade surface
   (CreateAnnotAsync + PageAnnot.RestoreEdit — the fork's generic
   CreateAnnot exposed, no fork changes). Toolbar undo/redo buttons
   after the annotation tools, Ctrl+Z / Ctrl+Y / Ctrl+Shift+Z, palette
   commands. Known limits (on purpose): annotations only, Dirty stays
   set after undoing to the opened state (object renumbering), ink and
   stamp geometry restores as rect+colors alone.

7. **Recents survive a restart (drop route)** - `fix/drop-recents`.
   Dropped PDFs bypassed OpenPath (the only entry point that records
   the system recent), so a dropped document showed in the launcher for
   the session and vanished on the next launch: recent-documents.json
   stayed frozen while settings.json kept updating at every quit. Fix:
   openDropped routes through OpenPath like every other open, and the
   launcher's recents persist in settings.json at quit (SettingsFile.Recents,
   filtered for missing files at load, merged with mygo's list at
   startup), so the launcher stays correct even if a future route
   forgets addSystemRecent. Probe runs (GOPDF_SCROLLTEST) point mygo's
   user data at the scratch dir so their opens never reach the user's
   real recent-documents.json.

8. **Fit modes fill the pane; documents open at custom 100%** - `fix/zoom-fit`.
   Fit Width and Fit Page drew every page at a fixed 900-DIP reading
   column on panes wider than that (the spec's old "max width 900px"),
   so Fit Width left growing margins instead of fitting. The cap is
   gone: pageDipScale is now a pure dipPerPt*z scale, one source of
   truth for the page box, highlights, selections, annotations and the
   zoom percent alike. spec §4's 900px line is amended to match.
   Documents now open in Custom zoom at 100% (the old default look,
   honestly labeled) instead of pretending to fit; Fit Width and Fit
   Page remain on the toolbar. Settings without a zoom mode fall back
   to Custom like the new default.

9. **In-app updates from GitHub releases** - `feat/in-app-updates`.
   Help menu Check for Updates (and the palette): mygo.Updater
   compares the running version with the newest published release
   (mygo.json updates.github, tagPrefix v), the dialog offers the
   version with its notes, and a click downloads the Ed25519-signed
   archive, swaps the files in place and relaunches (a dismissal
   mid-download installs anyway and reports through the status bar
   instead of restarting out of nowhere). The signing keypair comes
   from mygo keygen: the public key lives in mygo.json, the private
   key is the MYGO_UPDATER_PRIVATE_KEY Actions secret that release
   builds sign with; release.yml attaches the manifest, archive and
   SHA256SUMS to the draft release, and its artifact names follow
   mygo 0.11's installer naming. Version bumped to 0.2.0: the first
   updater-bearing release is installed once by hand, then updates
   arrive in-app. Dismissed-while-checking niceties (an automatic
   startup check behind a settings toggle) stay deferred.

10. **OCR for scanned pages** - `feat/ocr`. Recognize the text of a
    scanned (image-only) page through the OS OCR engine (Windows.Media.Ocr
    on Windows), show the recognized text in a side panel with a copy
    action, and make the action reachable from the command palette and the
    chrome. See `.briefs/ocr.md` for the brief of record.
11. **UI chrome coherence pass** - `feat/ui-polish`. Owner feedback: the
    chrome is not logical enough and not user-friendly enough (button
    placement, grouping, hierarchy, discoverability, cross-surface
    consistency between toolbar, menus, status bar, panels and palette).
    Design-led audit and restructure by the Neon design run; see
    `.briefs/ui-polish-neon.md`.
12. **FreeText tool (type-on-page text)** - `feat/freetext-tool`. The
    facade's existing AddFreeTextAsync exposed as a sixth annotation
    tool, app layer only. The annotation bar's Text button (after Square),
    the palette's Annotate: Text and Ctrl+Shift+X arm it; a click lands
    the default 220x36pt box at the click point (its anchor pulled back
    from the page's far edges so a corner click lands a whole box), a
    2pt+ drag the dragged rect (both clamped inside the page box), and
    the inline editor (the note editor's pattern) commits through
    AddFreeTextAsync with the same undo hook: Enter creates, empty text
    cancels, Escape sweeps the placement away, undo deletes, redo
    re-creates with the text. The letter T would collide with
    ReopenClosedTab on Windows (ui.Cmd IS ui.Ctrl there), so the chord
    is X. The existing-annot machinery needed nothing: the overlay,
    hit-testing, delete and restore already cover FreeText.
13. **Redone sticky notes stay visible** - `fix/sticky-note-restore-opacity`.
    commitNote's hand-built undo snapshot carried a zero-value Opacity,
    and RestoreEdit writes /CA for any value but 1, so a note undone and
    redone came back with /CA 0 and painted its icon at zero alpha. The
    snapshot now records the absent default, 1, the value the fork's
    listings report for created notes, and the keyboard redo test pins
    the restored note's opacity.

14. **PDF editing: page organization UI** - `feat/pdf-editing`. Wrap-only
    page organization over the existing go-fitz editing primitives
    (relative rotate CW/CCW with initial `/Rotate` detection, insert blank
    before/after, multi-page delete with destructive confirmation and
    last-page guard, multi-page PDF import with page-range parser,
    non-dirty page extraction, and targeted move up/down reorder). Anchored
    in the Thumbnails sidebar (8-icon strip, single/Shift/Cmd multi-select,
    right-click context menu) and mirrored in `Tools > Pages` (Windows and
    macOS), toolbar `More > Pages`, and Command Palette (`Page: ...`).
    Permission-gated on `CanOrganizePages` (`Assemble || Edit`) and
    `CanExtractPages`; clears annotation Undo/Redo and invalidates caches,
    search, OCR, and selection on edits. Covered by `internal/pdf` reopen
    oracles, `internal/app` Tester tests, and a 33-file external corpus
    validation pass recorded in `docs/pdf-editing-rationale.md` (31/31
    openable files passed, 2 expected skips; third-party PDFs not
    committed).

Deferred (documented, not scheduled): smart dark-mode page inversion,
installer polish across more locales; form-field filling, redaction and
metadata/layer editing (fork primitives ready, facade wrap + UI not yet
scheduled).

---
status: accepted
---

# The product pictures are re-cut from a sharper sheet

Decided by Denton, 2026-12-10: "here's a higher resolution spread of our assets, replace these into our site". How the new sheets are fed to the crop program was picked by Claude. Amends the resolution consequence of ADR 0049; the catalog, the file names and the crop program are unchanged.

## Context

ADR 0049 cut the 64 product pictures from one 1024 x 1024 sheet of 8 x 8 tiles, about 100 pixels of art each, and noted that this is soft on a large product page. Denton supplied the same 64 pictures as four 1024 x 1024 sheets of 4 x 4 tiles: the top-left, top-right, bottom-left and bottom-right quarters of the old sheet, each picture at twice the size.

## Decision

The four sheets are joined, in that order, into one 2048 x 2048 sheet with the old layout, and `go run ./scripts/cropsheet <sheet.png>` re-cuts it unchanged. It finds all 64 tiles; each picture is now 144 to 207 pixels square instead of 71 to 103. Every new crop was checked by eye against the old one: same picture, same order.

## Considered Options

- **Teach the crop program a 4 x 4, four-sheet layout.** Rejected: more code and a second name table for a layout used once, when a joined sheet already fits the program.
- **Join the sheets and re-cut** (chosen): no code change, and ADR 0049's "a sharper sheet replaces the files without code changes" holds.

## Consequences

- Product pages, cards and the Bag show sharper pictures. The repository grows by about the size of the 64 larger PNGs.
- The joined sheet is kept with the sprint assets outside the repository, like the first sheet.

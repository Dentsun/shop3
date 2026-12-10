---
status: accepted
---

# The catalog and its product pictures come from one product sheet

Decided by Denton, 2026-12-09 (sprint 8 approval: crop the product sheet, name the products from the pictures, the stamps become cats, the IDs and prices below). How the crop program finds the tiles, where a line's picture is read from, and the Black Tee's shared file were picked by Claude under his delegation, 2026-12-09. Replaces the catalog of ADR 0019 (the seed file, its rules and the products API are unchanged) and the `stamp-NN` slug of ADRs 0016 and 0024.

## Context

The catalog had 20 goods, socks among them, and 10 NFTs, "Shop3 Receipt Stamp #1" to "#10", with no pictures: `catalog.Product.Image` existed and was empty, the pages drew a labelled placeholder for goods and a coloured disc for a stamp, and the token metadata inlined an SVG of the stamp number. The page policy had no `img-src`, so a picture could not load.

Denton supplied one product sheet: a 1024 x 1024 image of 8 x 8 tiles, light frames on a light ground, each with a printed number that is unreliable (duplicates and typos). Odd columns are goods, even columns are pixel-art cats. A tile's art is about 100 pixels square.

## Decision

- **The catalog.** 33 goods and 32 cats, named from the pictures, in sheet order. Socks and stamps go. Goods categories are `tees`, `long-sleeves`, `crewnecks`, `hoodies`, `jackets`, `caps`, `bucket-hats` and `beanies`; cats are category `cats`, IDs `cat-01` to `cat-32` in sheet order.
- **IDs other repositories use stay.** `tee-black-m` and `tee-black-l` (35.00) and `cap-black` (18.00) keep their IDs and prices. Every other good gets a new descriptive ID (`hoodie-black`, `beanie-mustard`, ...).
- **Prices by category.** Tee 35.00, long sleeve 42.00, crewneck 48.00, hoodie 55.00, zip hoodie 60.00, coach jacket 75.00, work jacket 85.00, cap 18.00 or 20.00, bucket hat 22.00, beanie 15.00. Cats are 1.00 USDC, except King, Wizard, Fire and Spirit Flame Cat at 3.00 and Astronaut, Cyborg and Pirate Cat at 2.00. `cat-02`, Neon Visor Cat, is the 1.00 cat that examples and tests buy.
- **Sizes.** The Black Tee stays two products, one per size (`[M]`, `[L]`), grouped on the product page by name as before. Other clothing is one product with `sizes: [S, M, L, XL]`; headwear lists none.
- **Pictures.** `scripts/cropsheet` (standard library only) cuts the sheet once into `internal/web/static/products/<id>.png`, and the 64 files are committed and embedded with the other static files. It finds frame lines as thin runs that are not the ground colour (the top-left pixel) with ground three pixels either side, along at least a quarter of the sheet; tiles are the wide gaps between consecutive lines, the narrow ones being gutters with their grid line. Inside a frame, the art is every connected patch of ink at least a twentieth the size of the largest, so the printed number, which sits apart in a corner, is left out. Each crop is squared on the ground colour. The two Black Tee products share `tee-black.png`, so there are 64 files for 65 products and every file belongs to a product.
- **`image` carries the path**, `/static/products/<file>.png`, and the products API returns it as before. MCP `search_products` and `get_product` add `image_url`, the shop's public base URL plus that path, beside `purchase_url`.
- **Token metadata.** `cat-NN` mints as product number `NN`. `image` is the public base URL plus the cat's path. A token whose product the catalog no longer lists, or one without a picture, still gets an SVG of its number inlined as a `data:` URI.
- **Pages.** The grid, the product page, Bag lines and order lines show the picture with the product's name as alt text; cats draw with `image-rendering: pixelated`. The page policy adds `img-src 'self'` and nothing else. A line written before pictures existed shows none, never an empty `src`.
- **A line keeps its picture (P5).** A checkout line and an NFT order line copy the picture path from the catalog when they are written, like the name and the price. The Bag and order pages read it from the line, so the Bag page no longer reads the catalog.

## Considered Options

- **Crop by fixed coordinates.** Rejected: a re-cut sheet would need new numbers; finding the frames keeps "a sharper sheet replaces the files without code changes".
- **Find frames by how much of a column is not ground.** Rejected: on this sheet the cat art columns count about 850 of 1024 and the frame columns about 920, too close to separate safely.
- **One file per product ID** (two copies of the Black Tee). Rejected: two identical files, and "every file belongs to a product" then says nothing about a stray copy.
- **Read the order page's picture from the catalog by product ID.** Rejected: a product dropped later would lose its picture on past orders, and the order would read the catalog that P5 keeps it apart from.
- **Size selection for the four-size products.** Not built: a line item holds only a product and a quantity. See the limits below.

## Consequences

- **The sheet's resolution is a limit.** About 100 pixels of art a tile is fine for the grid and the Bag, and soft on a large product page. A sharper sheet with the same layout is re-cut with `go run ./scripts/cropsheet <sheet.png>`.
- **Sizes are not recorded.** A buyer of a four-size product cannot say which size; the product page shows the four sizes as tiles that all point at the one product. Recording a size needs a field on the line item and the session API, a later change.
- **Renamed IDs reach other repositories.** Allowance's scenarios and fixtures move to the new IDs in their own change; `tee-black-m`, `tee-black-l` and `cap-black` still work. Tests that bought `stamp-01` for 1.00 buy `cat-02`.
- **The contract keeps its name.** `ShopNFT` is still the "Shop3 Receipt Stamp" collection (`STAMP`): renaming it means a new deployment, which this change does not make. Only the catalog and the metadata change.
- **Old stamp tokens on an existing chain** now resolve as `cat-NN` of the same number. The local chain starts empty, so only a long-lived chain sees this.

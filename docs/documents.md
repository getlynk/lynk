# Document views

Publish the original file. The Go viewers render notebooks, tables, Markdown, code, archives and EPUBs on the content origin. A notebook's saved outputs can be read without running its cells.

Word, slides, spreadsheets, PDFs and media use a separate offline container. Without it, office documents are downloads and the page explains why. The hub reports `converter` with `state`, `image` and `why`. States are `missing`, `building`, `ready` and `no Docker`.

The release runs `convert/build` for amd64 and for arm64, each on a machine of that kind, and publishes both as one image. The hub pulls the matching release. On Linux it can also build from the running program. A development build uses its local executable.

Each document runs as an unprivileged user with no network, a read-only filesystem, no capabilities, no new privileges, 1,500 MiB of memory, three CPUs, 256 processes and a 600 MiB temporary filesystem. Only standard input and output cross the boundary. The outer timeout is 150 seconds.

- LibreOffice runs headlessly with macros disabled and link updates off. It exports pages to PDF and recalculates workbooks into OpenDocument. Go reads the XML, including rows, hidden cells, formulas, merges, comments, drawings and speaker notes.
- Poppler supplies text positions, links and page images. The viewer overlays selectable words and marks changes between versions. Up to 400 pages are rendered.
- SQLite opens read-only. HEIF and TIFF become WebP. FFmpeg supplies audio waveforms and video stills.
- A signed HTML preview uses Chromium in a fresh container. It sees only the supplied version through a loopback server. The default is a small preview. Use `size=desktop` or `size=mobile` with `as=preview` for other sizes.

The receiver accepts a bounded tar stream of regular files named made.json, text and WebP images. It rejects links, duplicate paths and unexpected names. Generated documents live in the store's made folder and expire after two months of disuse. Generated previews stay in memory.

## Checking the image

Run the image with the isolation flags in [image.go](../internal/artifact/image.go) and the extension as its argument. Supply the sample on stdin. Unpack each output into a separate folder named after the sample, including the extension. Set `LYNK_SAMPLE_RESULTS` to the parent and run `go test ./internal/artifact/...`. The tests check locked and broken documents, the 120-page PDF, headings, tables, formulas, chart presence, row heights and speaker notes. The notebook, EPUB and archive checks read the repository samples directly.

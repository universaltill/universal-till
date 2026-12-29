# Embedded receipt font (ADR-0294)

Vazirmatn v33.003, static Regular and Bold, **unmodified**, SIL Open Font
License 1.1 (`OFL.txt`, shipped with the font).

Source: <https://github.com/rastikerdar/vazirmatn/releases/tag/v33.003>,
`vazirmatn-v33.003.zip`.

| File | SHA-256 |
|---|---|
| release zip | `0a9afd41967e6f57096a56a181a23f81a2b999b62f1f2a4e4b26736580854fdb` |
| `fonts/ttf/Vazirmatn-Regular.ttf` | `b69fd4c680b8f3f225feabcc655a2c585d97627b8f5f5c0f9985e894069f3a56` |
| `fonts/ttf/Vazirmatn-Bold.ttf` | `f635fdbea28f265de395ba83b4b1570dcf2f58d13c65469e61903b1c2d2ae723` |
| `OFL.txt` | `17e355067c8284f47743a1ee3b1ef7ff684ff0601eda357f9353b10b3016ab31` |

`TestEmbeddedFontsAreTheUpstreamFiles` checks the three embedded files. Do not
subset, convert or edit them; a new version replaces both and updates the
checksums here, in the test and in `tools/gen-licenses/components.go`.

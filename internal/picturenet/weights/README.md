# Weights of the picture nets

These files are what three published nets learned, in the form
`internal/picturenet` reads. They are compiled into Imvault, so nothing is
downloaded when it runs.

| File | From | Used for |
| --- | --- | --- |
| `pictures.bin`, 8.1 MiB | TinyCLIP ViT-8M/16, picture half | what a photo shows |
| `words.bin`, 14.7 MiB | TinyCLIP ViT-8M/16, word half | what a search says |
| `merges.txt.gz`, 0.2 MiB | the word list of the same model | splitting words into parts |
| `faces.bin`, 0.2 MiB | YuNet, March 2023 | where faces are |

The TinyCLIP tables are stored with one byte for each number, in place of four.
YuNet is stored as published, without the part that finds eyes, nose and mouth.

## Sources

All three are under the MIT license. [LICENSES.txt](LICENSES.txt) has the texts.

- <https://huggingface.co/wkcn/TinyCLIP-ViT-8M-16-Text-3M-YFCC15M>, revision
  `a2a8c6eaa2549ad66eb7c31b85022bf58273a26c`
  - `model.safetensors`, SHA-256
    `9339ee3d736344d0ddcaa6c03edc9f89688f08caaea5401220885233da726fcc`
  - `tokenizer.json`, SHA-256
    `b556ac8c99757ffb677208af34bc8c6721572114111a6e0aaf5fa69ff0b8d842`
- <https://huggingface.co/opencv/face_detection_yunet>, revision
  `3cc26e7f1014a5ee5d74a42acee58bafc9d0a310`
  - `face_detection_yunet_2023mar.onnx`, saved as `yunet.onnx`, SHA-256
    `8f2383e4dd3cfbb4553ea8718107fc0423210dc964f9f4280604804ed2552fa4`

TinyCLIP was trained by its authors on photos and captions from YFCC15M, and
YuNet on WIDER FACE. No photo from either is included here.

## Making them again

Download the files above into one directory and run:

    go run ./scripts/gennets -models DIR

It refuses files with other checksums, and gives the same bytes every time.

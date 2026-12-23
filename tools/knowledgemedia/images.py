"""Writes pictures in the formats knowledge banks take.

    <reference>/.venv/bin/python tools/knowledgemedia/images.py DIRECTORY [large]

internal/knowledge/media/testdata/files holds the small ones.
"""

import io
import random
import struct
import sys
from pathlib import Path

from PIL import Image, ImageDraw

OUT = Path(sys.argv[1])
R = random.Random(7)


def scene(w, h, mode="RGB"):
    """A gradient with shapes: smooth and sharp parts, so that rounding shows."""
    small = Image.new("RGB", (9, 7))
    small.putdata([(R.randrange(256), R.randrange(256), R.randrange(256)) for _ in range(63)])
    image = small.resize((w, h), Image.Resampling.BICUBIC)
    draw = ImageDraw.Draw(image)
    for _ in range(12):
        x, y = R.randrange(w), R.randrange(h)
        draw.ellipse((x, y, x + w // 6 + 1, y + h // 6 + 1), fill=(R.randrange(256), R.randrange(256), R.randrange(256)))
        draw.line((R.randrange(w), R.randrange(h), x, y), fill=(R.randrange(256), 0, R.randrange(256)), width=1 + w // 200)
    if mode == "RGBA":
        alpha = Image.new("L", (5, 4))
        alpha.putdata([R.choice([0, 255, R.randrange(256)]) for _ in range(20)])
        image.putalpha(alpha.resize((w, h), Image.Resampling.BILINEAR))
        return image
    return image.convert(mode)


def put(name, image, **options):
    out = io.BytesIO()
    image.save(out, **options)
    (OUT / name).write_bytes(out.getvalue())


def variants(tag, w, h):
    rgb, rgba = scene(w, h), scene(w, h, "RGBA")
    put(f"{tag}-rgb.png", rgb, format="PNG")
    put(f"{tag}-rgba.png", rgba, format="PNG")
    put(f"{tag}-grey.png", rgb.convert("L"), format="PNG")
    put(f"{tag}-greyalpha.png", rgba.convert("LA"), format="PNG")
    put(f"{tag}-palette.png", rgb.quantize(40), format="PNG")
    put(f"{tag}-palette-clear.png", rgb.quantize(40), format="PNG", transparency=3)
    put(f"{tag}-key.png", rgb, format="PNG", transparency=rgb.getpixel((0, 0)))
    put(f"{tag}-bits.png", rgb.convert("1"), format="PNG")
    for sampling in ("4:4:4", "4:2:2", "4:2:0"):
        put(f"{tag}-{sampling.replace(':', '')}.jpg", rgb, format="JPEG", quality=88, subsampling=sampling)
    put(f"{tag}-progressive.jpg", rgb, format="JPEG", quality=70, progressive=True)
    put(f"{tag}-grey.jpg", rgb.convert("L"), format="JPEG")
    put(f"{tag}-cmyk.jpg", rgb.convert("CMYK"), format="JPEG")
    exif = Image.Exif()
    exif[0x112] = 6
    put(f"{tag}-turned.jpg", rgb, format="JPEG", exif=exif)
    put(f"{tag}-lossy.webp", rgb, format="WEBP", quality=80)
    put(f"{tag}-lossy-alpha.webp", rgba, format="WEBP", quality=80)
    put(f"{tag}-lossless.webp", rgb, format="WEBP", lossless=True)
    put(f"{tag}-lossless-alpha.webp", rgba, format="WEBP", lossless=True)
    others = [scene(w, h) for _ in range(2)]
    put(f"{tag}-moving.webp", rgb, format="WEBP", save_all=True, append_images=others, duration=50, quality=60)
    put(f"{tag}-moving-alpha.webp", rgba, format="WEBP", save_all=True, append_images=others, duration=50)
    put(f"{tag}.gif", rgb, format="GIF")
    put(f"{tag}-clear.gif", rgb.quantize(30), format="GIF", transparency=2)
    put(f"{tag}-moving.gif", rgb, format="GIF", save_all=True, append_images=others)
    put(f"{tag}.bmp", rgb, format="BMP")
    put(f"{tag}-palette.bmp", rgb.quantize(40), format="BMP")
    put(f"{tag}-alpha.bmp", rgba, format="BMP")
    put(f"{tag}-bits.bmp", rgb.convert("1"), format="BMP")
    for how in (None, "tiff_lzw", "tiff_deflate", "packbits"):
        put(f"{tag}-{how or 'raw'}.tiff", rgb, format="TIFF", compression=how)
    put(f"{tag}-alpha.tiff", rgba, format="TIFF", compression="tiff_lzw")
    put(f"{tag}-fax.tiff", rgb.convert("1"), format="TIFF", compression="group4")
    put(f"{tag}-turned.tiff", rgb, format="TIFF", tiffinfo={0x112: R.randint(2, 8)}, compression="tiff_lzw")
    put(f"{tag}-pages.tiff", rgb, format="TIFF", save_all=True, append_images=others, compression="tiff_lzw")


def main():
    if "large" in sys.argv:
        for tag, w, h in (("odd", 301, 517), ("page", 1240, 1754), ("photo", 4032, 3024), ("wide", 7001, 911), ("tall", 37, 2900)):
            variants(tag, w, h)
        return
    variants("small", 23, 17)
    put("kept.png", scene(300, 260), format="PNG")
    put("kept.jpg", scene(300, 260), format="JPEG")
    put("wide.webp", scene(1500, 300), format="WEBP", quality=30)
    put("tall.png", scene(20, 700), format="PNG")
    put("frame.gif", scene(40, 30), format="GIF")
    # A frame smaller than its screen.
    data = bytearray((OUT / "frame.gif").read_bytes())
    data[6:10] = struct.pack("<HH", 60, 50)
    (OUT / "frame.gif").write_bytes(data)
    png = (OUT / "small-rgb.png").read_bytes()
    (OUT / "cut.png").write_bytes(png[: len(png) // 2])
    (OUT / "cut.jpg").write_bytes((OUT / "small-420.jpg").read_bytes()[:500])
    (OUT / "nothing.png").write_bytes(b"not an image")
    (OUT / "photo.heic").write_bytes(b"\0\0\0\x18ftypheic\0\0\0\0mif1heic" + bytes(64))


main()

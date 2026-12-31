#!/usr/bin/env python3
"""Render the ZTEPlus mark (web/src/mark.svg) into fnOS icon PNGs with Pillow.

Outputs (relative to the repository root):
  fnos/template/ICON.PNG                      64x64
  fnos/template/ICON_256.PNG                  256x256
  fnos/template/app/ui/images/icon_64.png     64x64
  fnos/template/app/ui/images/icon_128.png    128x128
  fnos/template/app/ui/images/icon_256.png    256x256
"""
from pathlib import Path

from PIL import Image, ImageDraw

ROOT = Path(__file__).resolve().parents[2]
TEMPLATE = ROOT / "fnos" / "template"
UI_IMAGES = TEMPLATE / "app" / "ui" / "images"

S = 1024  # master canvas, geometry mirrors mark.svg (viewBox 0 0 40 40)


def master_icon() -> Image.Image:
    k = S / 40.0
    # 1) linear gradient #3dd6a6 -> #0c8f6c along vector (4,2) -> (36,38)
    grad = Image.new("RGB", (S, S))
    px = grad.load()
    vx, vy = 32.0, 36.0
    vv = vx * vx + vy * vy
    for y in range(S):
        uy = y / k - 2.0
        for x in range(S):
            ux = x / k - 4.0
            t = (ux * vx + uy * vy) / vv
            t = 0.0 if t < 0 else (1.0 if t > 1 else t)
            px[x, y] = (
                round(0x3D + (0x0C - 0x3D) * t),
                round(0xD6 + (0x8F - 0xD6) * t),
                round(0xA6 + (0x6C - 0xA6) * t),
            )

    img = Image.new("RGBA", (S, S), (0, 0, 0, 0))
    mask = Image.new("L", (S, S), 0)
    ImageDraw.Draw(mask).rounded_rectangle([1 * k, 1 * k, 39 * k, 39 * k], radius=12 * k, fill=255)
    img.paste(grad, (0, 0), mask)

    d = ImageDraw.Draw(img)
    stroke = 2.7 * k
    white = (255, 255, 255, 255)

    def polyline(points, closed=False):
        pts = [(x * k, y * k) for x, y in points]
        if closed:
            pts = pts + [pts[0]]
        d.line(pts, fill=white, width=round(stroke), joint="curve")
        r = stroke / 2.0
        for x, y in pts:
            d.ellipse([x - r, y - r, x + r, y + r], fill=white)

    # roof: M11.4 19.4 20 12.6l8.6 6.8
    polyline([(11.4, 19.4), (20.0, 12.6), (28.6, 19.4)])
    # body: M14.2 18.7v8h11.6v-8
    polyline([(14.2, 18.7), (14.2, 26.7), (25.8, 26.7), (25.8, 18.7)])
    # dot: circle cx=20 cy=22.6 r=2.1
    r = 2.1 * k
    cx, cy = 20.0 * k, 22.6 * k
    d.ellipse([cx - r, cy - r, cx + r, cy + r], fill=white)
    return img


def save_sizes(master: Image.Image, target: Path, sizes) -> None:
    target.mkdir(parents=True, exist_ok=True)
    for size in sizes:
        out = master.resize((size, size), Image.LANCZOS).convert("RGBA")
        bg = Image.new("RGB", (size, size), (0, 0, 0))
        # keep alpha for rounded corners; save RGBA PNG (sRGB)
        out.save(target / f"icon_{size}.png", "PNG", optimize=True)


def main() -> None:
    master = master_icon()
    m256 = master.resize((256, 256), Image.LANCZOS).convert("RGB")
    m64 = master.resize((64, 64), Image.LANCZOS).convert("RGB")

    m64.save(TEMPLATE / "ICON.PNG", "PNG", optimize=True)
    m256.save(TEMPLATE / "ICON_256.PNG", "PNG", optimize=True)

    UI_IMAGES.mkdir(parents=True, exist_ok=True)
    for size, src in ((64, m64), (128, master.resize((128, 128), Image.LANCZOS).convert("RGB")), (256, m256)):
        src.save(UI_IMAGES / f"icon_{size}.png", "PNG", optimize=True)

    print("icons written to", TEMPLATE)


if __name__ == "__main__":
    main()

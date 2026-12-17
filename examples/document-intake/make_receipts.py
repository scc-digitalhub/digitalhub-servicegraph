#!/usr/bin/env python3

# SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
#
# SPDX-License-Identifier: Apache-2.0

"""
Draws the two receipts of the example, receipt-cafe.png and
receipt-hardware.png. The shops, the VAT numbers and the amounts are made up;
the VAT numbers have a correct check digit. The lines of the second receipt
do not add up to its total, on purpose.

Run in a container with Pillow and the DejaVu fonts, for example:

  docker run --rm -v "$PWD:/out" -w /out python:3.11-slim sh -c \
    "apt-get update -qq && apt-get install -y -qq fonts-dejavu-core > /dev/null && \
     pip install -q pillow && python make_receipts.py"
"""

from PIL import Image, ImageDraw, ImageFont

FONT = "/usr/share/fonts/truetype/dejavu/DejaVuSansMono.ttf"
BOLD = "/usr/share/fonts/truetype/dejavu/DejaVuSansMono-Bold.ttf"
WIDTH = 32  # characters per line

RECEIPTS = {
    "receipt-cafe.png": [
        ("center", "CAFFE CENTRALE S.R.L.", True),
        ("center", "Via Roma 12, 38122 Trento", False),
        ("center", "P.IVA 01234567897", False),
        ("rule",),
        ("left", "14/12/2026 08:42      Cassa 1", False),
        ("rule",),
        ("item", "2 x Cappuccino", "3.20"),
        ("item", "1 x Brioche", "1.30"),
        ("item", "1 x Spremuta d'arancia", "3.50"),
        ("rule",),
        ("item", "TOTALE EUR", "8.00", True),
        ("item", "di cui IVA 10%", "0.73"),
        ("rule",),
        ("center", "Grazie e arrivederci", False),
    ],
    "receipt-hardware.png": [
        ("center", "FERRAMENTA ROSSI", True),
        ("center", "Via Verdi 3, 38068 Rovereto", False),
        ("center", "P.IVA 09876543217", False),
        ("rule",),
        ("left", "15/12/2026 17:05      Cassa 2", False),
        ("rule",),
        ("item", "Viti 4x40 (100 pz)", "6.90"),
        ("item", "Colla vinilica 250 ml", "4.50"),
        ("item", "Pennello 30 mm", "3.20"),
        ("rule",),
        ("item", "TOTALE EUR", "15.60", True),
        ("item", "di cui IVA 22%", "2.81"),
        ("rule",),
        ("center", "Arrivederci", False),
    ],
}


def draw(lines, path):
    font = ImageFont.truetype(FONT, 22)
    bold = ImageFont.truetype(BOLD, 22)
    char_w = font.getbbox("M")[2]
    margin, step = 40, 34
    image = Image.new("RGB", (WIDTH * char_w + 2 * margin, len(lines) * step + 2 * margin), "white")
    d = ImageDraw.Draw(image)
    y = margin
    for line in lines:
        kind = line[0]
        if kind == "rule":
            d.line((margin, y + step // 2, image.width - margin, y + step // 2), fill="black", width=1)
        elif kind == "item":
            text = line[1].ljust(WIDTH - len(line[2])) + line[2]
            d.text((margin, y), text, fill="black", font=bold if len(line) > 3 else font)
        else:
            text = line[1].center(WIDTH) if kind == "center" else line[1]
            d.text((margin, y), text, fill="black", font=bold if line[2] else font)
        y += step
    image.save(path)


for name, lines in RECEIPTS.items():
    draw(lines, name)
    print("Wrote", name)

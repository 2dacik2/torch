"""Draws winres/icon.png, the same pixel torch as in the window."""
from PIL import Image, ImageDraw
im = Image.new("RGBA", (16, 16))
d = ImageDraw.Draw(im)
for box, c in [((6, 7, 7, 15), "#7a5230"), ((8, 7, 9, 15), "#5a3a20"), ((5, 2, 10, 6), "#ff8a1f"),
               ((6, 1, 8, 1), "#ff8a1f"), ((6, 4, 9, 6), "#ffe08a")]:
    d.rectangle(box, fill=c)
im.resize((256, 256), Image.NEAREST).save("winres/icon.png")

"""Generate NebulaGate icons, comparison PNG and an amd64 Windows resource object."""

import argparse
import math
from pathlib import Path
import struct
import zlib


ROOT = Path(__file__).resolve().parent.parent
MAIN_SIZES = (16, 24, 32, 48, 256)
TRAY_SIZES = (16, 32)
STYLES = ("main", "idle", "ready", "yield", "fault")
DARK = (18, 20, 34)
PREVIEW_BG = (20, 22, 36)
CYAN = (167, 228, 246)
LILAC = (163, 137, 225)
PALE = (225, 250, 254)
COOL = (103, 213, 240)
VIOLET = (138, 108, 214)
LIGHT_BLUE = (49, 98, 203)
LIGHT_PURPLE = (107, 53, 175)
LIGHT_WHITE = (255, 255, 255)


def mix(a, b, t):
    return tuple(round(x + (y - x) * t) for x, y in zip(a, b))


def rounded(x, y, left, top, right, bottom, radius):
    dx = max(left + radius - x, 0, x - right + radius)
    dy = max(top + radius - y, 0, y - bottom + radius)
    return dx * dx + dy * dy <= radius * radius


def ramp(value, low=0.0, high=1.0):
    return max(0.0, min(1.0, (value - low) / (high - low)))


def gate(x, y, outer, inner, top, inset, foot, line):
    """Two upright thresholds joined by a short foot on each side."""
    side = abs(x - 8)
    for edge, crown in ((outer, top), (inner, top + inset)):
        if abs(y - crown) <= line and side <= edge + line:
            return True
        if abs(side - edge) <= line and crown <= y <= foot:
            return True
    return abs(y - foot) <= line and inner <= side <= outer


def star(x, y, cx, cy, rx, ry, power):
    return (abs(x - cx) / rx) ** power + (abs(y - cy) / ry) ** power <= 1


def orbit(x, y):
    """Signed distance near a tilted ellipse, plus its angular position."""
    dx, dy = x - 8, y - 8.5
    u = .891 * dx - .454 * dy
    v = .454 * dx + .891 * dy
    a, b = 6.5, 1.78
    radius = math.hypot(u / a, v / b)
    if radius < .6 or radius > 1.45:
        return math.inf, 0
    slope = math.hypot(u / (a * a), v / (b * b)) / radius
    return abs(radius - 1) / slope, math.atan2(v / b, u / a)


def main_pixel(x, y, size, light=False):
    tiny = size == 16
    edge = .25 if size > 24 else .39
    radius = 3.65
    if not rounded(x, y, edge, edge, 16 - edge, 16 - edge, radius):
        return (0, 0, 0, 0)
    border = .27 if size > 24 else .37
    if not rounded(x, y, edge + border, edge + border,
                   16 - edge - border, 16 - edge - border, radius - border):
        if light:
            return (*mix((244, 247, 252), (195, 206, 226), y / 16), 255)
        return (*mix((66, 72, 97), (47, 50, 72), y / 16), 255)

    if light:
        background = mix(LIGHT_WHITE, (241, 245, 252), ramp(y, 2, 15))
        top_color, bottom_color = LIGHT_BLUE, LIGHT_PURPLE
        star_top, star_bottom = (42, 111, 202), (118, 48, 175)
    else:
        background = DARK
        top_color, bottom_color = CYAN, LILAC
        star_top, star_bottom = PALE, (197, 172, 251)
    # Keep the strong glow in the dark edition; the white plate just gets a cool tint.
    glow = max(0.0, 1 - math.hypot((x - 8) / 5.1, (y - 7.6) / 5.2)) ** 2
    color = mix(background, LIGHT_BLUE, glow * .06) if light else mix(
        background, mix(VIOLET, COOL, ramp(10 - y, 0, 4)), glow * .56)
    distance, angle = orbit(x, y)
    orbit_width = .35 if tiny else (.25 if size <= 32 else .18)
    front = angle >= -.62 or angle <= -2.7
    if not front and distance <= orbit_width:
        # The rear arc is barely visible against the upper half of the portal.
        visibility = max(ramp(-angle, .72, 1.08) * (1 - ramp(-angle, 1.17, 1.65)) * .32,
                         ramp(-angle, 2.33, 2.68) * .63)
        color = mix(color, mix(bottom_color, top_color, x / 16), visibility)

    line = .45 if tiny else (.28 if size <= 32 else .18)
    outer, inner = (4.5, 2.5) if tiny else (4.15, 2.93)
    top, inset, foot = (2.5, 2, 13.5) if tiny else (3.08, 1.18, 12.85)
    if gate(x, y, outer, inner, top, inset, foot, line):
        color = mix(top_color, bottom_color, ramp(y, 3, 13))
    if star(x, y, 8.03, 7.7, 2 if tiny else 1.8, 2.1 if tiny else 1.88, .74 if tiny else .64):
        color = mix(star_top, star_bottom, ramp(y, 6.35 if light else 7.35, 9.45))

    if front:
        # Clearance in the plate color breaks the posts where the near arc passes.
        if distance <= orbit_width + (.21 if tiny else .29):
            color = mix(color, background, .9)
        if distance <= orbit_width:
            color = mix(bottom_color, top_color, ramp(x, 2.3, 13.7))
            end_fade = ramp(angle, -2.99, -2.7) if angle < -2 else ramp(-angle, .28, .62)
            color = mix(color, background, .45 * end_fade)
    return (*color, 255)


TRAY_COLORS = {
    "idle": ((184, 192, 211), (152, 160, 185), (200, 209, 230)),
    "ready": ((175, 247, 251), (160, 123, 251), (225, 253, 255)),
    "yield": ((255, 208, 130), (234, 163, 75), (255, 218, 157)),
    "fault": ((248, 128, 160), (207, 68, 115), (255, 155, 183)),
}


def tray_pixel(style, x, y, size):
    tiny = size == 16
    inset = .33 if tiny else .55
    border = .35 if tiny else .27
    radius = 2.57
    if not rounded(x, y, inset, inset, 16 - inset, 16 - inset, radius):
        return (0, 0, 0, 0)
    top, bottom, core = TRAY_COLORS[style]
    if not rounded(x, y, inset + border, inset + border,
                   16 - inset - border, 16 - inset - border, radius - border):
        return (*mix((60, 65, 84), (43, 46, 64), y / 16), 255)
    color = mix((21, 23, 37), top, .11 * max(0, 1 - math.hypot(x - 8, y - 7.1) / 6.9))
    width = .46 if tiny else .27
    outer, inner = (4.5, 2.5) if tiny else (4.43, 2.98)
    top_y, gap, foot = (3.5, 2, 12.5) if tiny else (3.12, 1.4, 12.62)
    if gate(x, y, outer, inner, top_y, gap, foot, width):
        broken = style == "fault" and ((x > 11.6 and 6.42 < y < 9.8) or (10.5 < x < 11.7 and 9.2 < y < 10.3))
        if not broken:
            color = mix(top, bottom, ramp(y, 3.2, 12.6))
    if star(x, y, 8, 7.72, 1.95 if tiny else 1.78, 2.02 if tiny else 1.83, .77 if tiny else .67):
        color = mix(core, bottom, ramp(y, 7.8, 9.8) * .42)
    if style == "yield":
        cx, cy = (11.5, 11.5) if tiny else (11.5, 11.55)
        distance = math.hypot(x - cx, y - cy)
        if distance < (2.76 if tiny else 2.57):
            color = (25, 21, 31)
        if distance < (2.31 if tiny else 2.17):
            color = mix((255, 206, 124), (237, 159, 67), ramp(y, 9.5, 13.6))
            low, high, half_height = (.52, 1.48, 1.28) if tiny else (.37, 1.03, 1.03)
            if low < abs(x - cx) < high and abs(y - cy) < half_height:
                color = (65, 40, 24)
    return (*color, 255)


def render(style, size):
    def sample(x, y):
        if style in ("main", "light"):
            return main_pixel(x, y, size, light=style == "light")
        return tray_pixel(style, x, y, size)

    # Average in premultiplied space so transparent edges keep their hue.
    scale = 4 if size <= 48 else 2
    count = scale * scale
    pixels = bytearray()
    for y in range(size):
        for x in range(size):
            samples = [sample((x + (i + .5) / scale) * 16 / size,
                              (y + (j + .5) / scale) * 16 / size)
                       for j in range(scale) for i in range(scale)]
            alpha = sum(p[3] for p in samples)
            rgb = [round(sum(p[i] * p[3] for p in samples) / alpha) for i in range(3)] if alpha else [0, 0, 0]
            pixels.extend((*rgb, round(alpha / count)))
    return bytes(pixels)


def png(width, height, pixels):
    def chunk(name, data):
        return struct.pack(">I", len(data)) + name + data + struct.pack(">I", zlib.crc32(name + data))

    rows = b"".join(b"\0" + pixels[i:i + width * 4] for i in range(0, len(pixels), width * 4))
    # Stored DEFLATE blocks are reproducible across Python/zlib versions.
    stream = bytearray(b"\x78\x01")
    for i in range(0, len(rows), 65535):
        block = rows[i:i + 65535]
        stream.extend(struct.pack("<BHH", int(i + len(block) == len(rows)), len(block), len(block) ^ 65535))
        stream.extend(block)
    stream.extend(struct.pack(">I", zlib.adler32(rows)))
    return (b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", width, height, 8, 6, 0, 0, 0))
            + chunk(b"IDAT", stream) + chunk(b"IEND", b""))


def icon_frame(size, rgba):
    if size == 256:
        return png(size, size, rgba)
    mask_stride = (size + 31) // 32 * 4
    mask = bytearray(size * mask_stride)
    bgra = bytearray()
    for row in range(size):
        for x in range(size):
            i = ((size - 1 - row) * size + x) * 4
            r, g, b, a = rgba[i:i + 4]
            bgra.extend((b, g, r, a))
            if a == 0:
                mask[row * mask_stride + x // 8] |= 0x80 >> (x % 8)
    header = struct.pack("<IiiHHIIiiII", 40, size, size * 2, 1, 32, 0, len(bgra), 0, 0, 0, 0)
    return header + bgra + mask


def icon_directory(frames, group=False):
    header = struct.pack("<HHH", 0, 1, len(frames))
    offset = 6 + 16 * len(frames)
    for size, image_id, data in frames:
        header += struct.pack("<BBBBHHI", size % 256, size % 256, 0, 0, 1, 32, len(data))
        header += struct.pack("<H" if group else "<I", image_id if group else offset)
        offset += len(data)
    return header if group else header + b"".join(data for _, _, data in frames)


def version_info():
    def block(key, value=b"", children=b"", text=False):
        header = bytearray(struct.pack("<HHH", 0, len(value) // 2 if text else len(value), int(text)))
        header.extend((key + "\0").encode("utf-16le"))
        header.extend(b"\0" * (-len(header) % 4))
        header.extend(value)
        if children:
            header.extend(b"\0" * (-len(header) % 4))
            header.extend(children)
        struct.pack_into("<H", header, 0, len(header))
        return bytes(header)

    def siblings(*items):
        return b"".join(item + b"\0" * (-len(item) % 4) for item in items)

    strings = siblings(*(block(key, (value + "\0").encode("utf-16le"), text=True)
                         for key, value in (("FileDescription", "NebulaGate"), ("ProductName", "NebulaGate"),
                                            ("OriginalFilename", "NebulaGate.exe"),
                                            ("FileVersion", "0.0.0.0"), ("ProductVersion", "0.0.0.0"))))
    fixed = struct.pack("<13I", 0xFEEF04BD, 0x10000, 0, 0, 0, 0, 0x3f, 0, 0x40004, 1, 0, 0, 0)
    return block("VS_VERSION_INFO", fixed, siblings(
        block("StringFileInfo", children=block("040904B0", children=strings, text=True), text=True),
        block("VarFileInfo", children=block("Translation", struct.pack("<HH", 1033, 1200)), text=True)))


def resource_object(resources):
    """One COFF .rsrc section, with an RVA relocation for each PE resource leaf."""
    section = bytearray()
    leaves = []

    def reserve(size):
        offset = len(section)
        section.extend(b"\0" * size)
        return offset

    def directory(nodes):
        base = reserve(16 + 8 * len(nodes))
        struct.pack_into("<H", section, base + 14, len(nodes))
        for index, (key, value) in enumerate(sorted(nodes.items())):
            if isinstance(value, dict):
                child = directory(value) | 0x80000000
            else:
                child = reserve(16)
                leaves.append((child, value))
            struct.pack_into("<II", section, base + 16 + index * 8, key, child)
        return base

    directory({kind: {key: {1033: data} for key, data in items.items()} for kind, items in resources.items()})
    relocs = bytearray()
    for entry, data in leaves:
        offset = reserve(len(data) + (-len(data) % 4))
        section[offset:offset + len(data)] = data
        struct.pack_into("<II", section, entry, offset, len(data))
        relocs.extend(struct.pack("<IIH", entry, 0, 3))  # IMAGE_REL_AMD64_ADDR32NB
    raw = 60
    reloc_at = raw + len(section)
    symbols = reloc_at + len(relocs)
    header = struct.pack("<HHIIIHH", 0x8664, 1, 0, symbols, 1, 0, 0)
    section_header = struct.pack("<8sIIIIIIHHI", b".rsrc", 0, 0, len(section), raw, reloc_at, 0,
                                 len(leaves), 0, 0x40300040)
    symbol = struct.pack("<8sIhHBB", b".rsrc", 0, 1, 0, 3, 0)
    return header + section_header + section + relocs + symbol + struct.pack("<I", 4)


def place(panel, width, rgba, size, scale, left, top, bg):
    for y in range(size * scale):
        for x in range(size * scale):
            i = 4 * ((y // scale) * size + x // scale)
            rgb = mix(bg, rgba[i:i + 3], rgba[i + 3] / 255)
            j = 4 * ((top + y) * width + left + x)
            panel[j:j + 4] = bytes((*rgb, 255))


def place_main_row(panel, width, images, style, bg):
    for size, scale, left, top in ((16, 3, 20, 24), (24, 2, 86, 24), (32, 2, 160, 24),
                                   (48, 2, 250, 24), (256, 1, 388, 16)):
        place(panel, width, images[style, size], size, scale, left, top, bg)


def comparison(images):
    width, height = 672, 528
    panel = bytearray((*PREVIEW_BG, 255) * (width * height))
    place_main_row(panel, width, images, "main", (46, 49, 70))
    for i, style in enumerate(STYLES[1:]):
        left = 24 + 160 * i
        for top, bg in ((288, (32, 33, 43)), (408, (112, 114, 128))):
            place(panel, width, images[style, 16], 16, 3, left, top, bg)
            place(panel, width, images[style, 32], 32, 2, left + 52, top, bg)
            place(panel, width, images[style, 16], 16, 1, left, top + 74, bg)
            place(panel, width, images[style, 32], 32, 1, left + 52, top + 74, bg)
    return png(width, height, panel)


def light_preview(images):
    width, height = 672, 288
    bg = (223, 229, 240)
    panel = bytearray((*bg, 255) * (width * height))
    place_main_row(panel, width, images, "light", bg)
    for size, left in ((16, 20), (24, 86), (32, 160), (48, 250)):
        place(panel, width, images["light", size], size, 1, left, 148, bg)
    return png(width, height, panel)


def generate():
    images = {}
    resources = {3: {}, 14: {}, 16: {1: version_info()}}
    files = {}
    for group, style in enumerate(STYLES, 101):
        frames = []
        for size in MAIN_SIZES if style == "main" else TRAY_SIZES:
            image = images[style, size] = render(style, size)
            image_id = len(resources[3]) + 201
            frame = resources[3][image_id] = icon_frame(size, image)
            frames.append((size, image_id, frame))
        resources[14][group] = icon_directory(frames, group=True)
        filename = "NebulaGate.ico" if style == "main" else f"tray-{style}.ico"
        files[ROOT / "assets" / filename] = icon_directory(frames)
    # The alternate palette is a standalone asset, not a PE resource.
    light_frames = []
    for size in MAIN_SIZES:
        image = images["light", size] = render("light", size)
        light_frames.append((size, 0, icon_frame(size, image)))
    files[ROOT / "assets" / "NebulaGate-Light.ico"] = icon_directory(light_frames)
    files[ROOT / "assets" / "NebulaGate-Light-preview.png"] = light_preview(images)
    files[ROOT / "assets" / "NebulaGate-preview.png"] = comparison(images)
    files[ROOT / "cmd" / "nebulagate" / "nebula_windows_amd64.syso"] = resource_object(resources)
    return files


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--check", action="store_true", help="verify committed assets without writing")
    args = parser.parse_args()
    for path, data in generate().items():
        if args.check:
            if not path.is_file() or path.read_bytes() != data:
                raise SystemExit(f"Stale or missing: {path.relative_to(ROOT)}")
        else:
            path.write_bytes(data)

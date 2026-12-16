"""One bounded, CPU-only EVA02 inference. No network, file input or persistent session."""
import csv
import io
import json
from pathlib import Path
import sys
import time

import numpy as np
from PIL import Image, ImageOps
import onnxruntime as ort

sys.path.insert(0, str(Path(__file__).resolve().parent))
from vision_assets import asset


def pixels(data, size):
    with Image.open(io.BytesIO(data), formats=["PNG", "JPEG", "WEBP"]) as src:
        if src.width * src.height > 16000000 or max(src.size) > 8192 or getattr(src, "is_animated", False):
            raise ValueError("unsupported dimensions")
        img = ImageOps.exif_transpose(src).convert("RGBA")
        side = max(img.size)
        canvas = Image.new("RGB", (side, side), "white")
        canvas.paste(img, ((side-img.width)//2, (side-img.height)//2), img)
        rgb = canvas.resize((size, size), Image.Resampling.BICUBIC)
        return np.ascontiguousarray(np.asarray(rgb, dtype=np.float32)[None, :, :, ::-1])


def predict(session, tags, data, general_threshold=.35):
    inp, = session.get_inputs()
    _, height, width, channels = inp.shape
    if not (height == width and 0 < width <= 1024 and channels == 3):
        raise ValueError("unexpected WD shape")
    scores, = session.run(None, {inp.name: pixels(data, width)})
    if scores.shape != (1, len(tags)) or not np.isfinite(scores).all():
        raise ValueError("model/tag mismatch")
    ranked = sorted(zip(scores[0], tags), key=lambda item: -item[0])
    result = {}
    for category, name, threshold, limit in [("9", "ratings", 0, 4), ("0", "general", general_threshold, 48),
                                              ("4", "characters", .85, 10)]:
        result[name] = {row["name"]: round(float(score), 4) for score, row in
                        [(s, t) for s, t in ranked if t["category"] == category and s >= threshold][:limit]}
    result["wai_prompt"] = ", ".join(tag.replace("_", " ").replace("(", r"\(").replace(")", r"\)")
                                     for tag in result["general"])
    return result


def main(threshold=.35):
    if not 0 <= threshold <= 1:
        raise ValueError("invalid WD threshold")
    # The launcher obtains the protected response before creating the private
    # pipe. Expire the handoff even if imports or integrity checks stall.
    issued = int(sys.stdin.buffer.readline(24))
    data = sys.stdin.buffer.read((8 << 20) + 1)
    if not data or len(data) > 8 << 20:
        raise ValueError("invalid input size")
    with asset("selected_tags.csv").open(encoding="utf-8-sig", newline="") as f:
        tags = list(csv.DictReader(f))
    model = asset("model.onnx")
    options = ort.SessionOptions()
    options.intra_op_num_threads = 3
    options.inter_op_num_threads = 1
    options.enable_cpu_mem_arena = False
    if not 0 <= time.time_ns() // 1000000 - issued < 90000:
        raise ValueError("expired launcher handoff")
    session = ort.InferenceSession(str(model), sess_options=options, providers=["CPUExecutionProvider"])
    print(json.dumps(predict(session, tags, data, threshold), ensure_ascii=True))


if __name__ == "__main__":
    main(float(sys.argv[1]) if len(sys.argv) > 1 else .35)

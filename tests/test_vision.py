"""Offline fixtures only. The real projector is hashed; no reader/engine is launched."""
import io
import json
import os
from pathlib import Path
import sys
import tempfile
import time
import unittest
from types import SimpleNamespace
from unittest.mock import patch

HERE = Path(__file__).resolve().parent
sys.path[:0] = [str(HERE.parent / "cmd" / "nebulagate" / "bridge"), "E:/Strata/vision-env/test", "E:/Strata/control"]
import launcher
import preview_bridge as bridge
import wd_worker as wd
from PIL import Image
from onnx import helper as h, TensorProto


class VisionTests(unittest.TestCase):
    def test_cpu_graph(self):
        # Channel means on a 2x2 synthetic fixture expose BGR order, alpha,
        # white padding, scaling, category filtering and confidence cutoffs.
        src = Image.new("RGBA", (2, 1), (255, 0, 0, 255))
        src.putpixel((1, 0), (0, 0, 0, 0))
        out = io.BytesIO()
        src.save(out, "PNG")
        data = out.getvalue()
        graph = h.make_graph([
            h.make_node("ReduceMean", ["pixels"], ["means"], axes=[1, 2], keepdims=0),
            h.make_node("Div", ["means", "divisor"], ["scores"])
        ], "fixture", [h.make_tensor_value_info("pixels", TensorProto.FLOAT, [1, 2, 2, 3])],
           [h.make_tensor_value_info("scores", TensorProto.FLOAT, [1, 3])],
           [h.make_tensor("divisor", TensorProto.FLOAT, [1], [255])])
        model = h.make_model(graph, opset_imports=[h.make_opsetid("", 17)], ir_version=9)
        session = wd.ort.InferenceSession(model.SerializeToString(), providers=["CPUExecutionProvider"])
        tags = [{"name": n, "category": c} for n, c in [("fiction", "4"), ("blue", "9"), ("red_flower", "0")]]
        self.assertEqual(wd.predict(session, tags, data), {"ratings":{"blue":.75}, "characters":{},
                         "general":{"red_flower":1.0}, "wai_prompt":"red flower"})
        general = [dict(t, category="0") for t in tags]
        self.assertEqual(list(wd.predict(session, general, data, .9)["general"]), ["red_flower"])
        self.assertEqual(len(wd.predict(session, general, data, .7)["general"]), 3)
        with self.assertRaises(ValueError):
            wd.predict(session, tags[:-1], data)
        # Exercise the actual pipe parser, CSV order and provider selection.
        # No filesystem model path may reach the runtime in this test.
        with tempfile.TemporaryDirectory() as tmp, patch.object(wd, "asset") as asset, \
                patch.object(wd.ort, "InferenceSession", return_value=session) as create:
            csv = Path(tmp)/"fixture.csv"
            csv.write_text("name,category\nfiction,4\nblue,9\nred_flower,0\n")
            asset.side_effect = lambda name: csv if name.endswith(".csv") else "fixture"
            for timestamp in (0, time.time_ns()//1000000):
                buf = io.BytesIO(str(timestamp).encode()+b"\n"+data)
                with patch.object(sys,"stdin",SimpleNamespace(buffer=buf)), patch.object(sys,"stdout",io.StringIO()) as out:
                    if not timestamp:
                        with self.assertRaises(ValueError):
                            wd.main()
                        create.assert_not_called()
                    else:
                        wd.main()
                        self.assertEqual(json.loads(out.getvalue())["wai_prompt"],"red flower")
                        self.assertEqual(create.call_args.kwargs["providers"],["CPUExecutionProvider"])

    def test_receipt_and_readiness(self):
        with tempfile.TemporaryDirectory() as tmp, patch.object(launcher,"STATE",Path(tmp)), \
                patch.object(bridge, "configure_vision"), patch("wincache.cleanup") as cleanup:
            run = Path(tmp)
            cfg = {"_native_launch":{"version":"0.1.74"}}
            with self.assertRaises(launcher.LauncherError):
                bridge.vision_cleanup(run,cfg)
            cleanup.assert_not_called()
            launcher.write_json(run / "cache-auto.json", True)
            for result in ("partial", "skipped", "failed"):
                cleanup.return_value = {"outcome":result}
                with self.assertRaises(launcher.LauncherError):
                    bridge.vision_cleanup(run,cfg)
            cleanup.return_value = {"outcome":"completed"}
            bridge.vision_cleanup(run,cfg)
            self.assertEqual(cleanup.call_count, 4)
        row = {"id":bridge.MIAOMIAO, "architecture":{"input_modalities":["text"]}}
        with self.assertRaises(launcher.LauncherError):
            bridge.verify_vision([row],bridge.MIAOMIAO)
        row["architecture"]["input_modalities"].append("image")
        bridge.verify_vision([row],bridge.MIAOMIAO)

    def test_real_preset(self):
        local = Path(os.environ["LOCALAPPDATA"]) / "Strata"
        src = local / "install" / ("strata-"+bridge.MIAOMIAO+".json")
        exe = local / "components/shapes/q4_lite/engine/0.1.74-windows-x86_64-cuda-cuda13/strata.exe"
        c = bridge.prepare(src,"strata",exe,None)
        c["args"] = bridge.elastic_args(c["args"])
        initial = list(c["args"])
        bridge.configure_vision(c,"0.1.74")
        self.assertEqual(c["args"],initial+["--vision"])
        self.assertEqual(c["args"][c["args"].index("--spec")+1],"3")
        self.assertIn("--mtp",c["args"])
        self.assertFalse(c["vision"]["gpu"])
        cfg = json.loads((HERE/"vision-opencode.json").read_text())
        caps = cfg["providers"]["strata"]["models"][bridge.MIAOMIAO]["capabilities"]
        self.assertEqual(caps["input"],["text","image"])


if __name__ == "__main__":
    unittest.main()

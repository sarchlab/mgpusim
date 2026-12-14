"""Exercise the archive allowlist and failure behavior without network access."""

import hashlib
import json
from pathlib import Path
import re
import tempfile
import unittest
from unittest.mock import patch

from prepare_gfx942 import DIGESTS, prepare, release_url

ROOT = Path(__file__).resolve().parents[3]


class ArchiveTest(unittest.TestCase):
    def test_all_downloads(self):
        workflow = (ROOT / ".github/workflows/mi300x_calibration_batch.yml").read_text()
        condition = workflow.split("Prepare the pinned library gfx942 archives")[1].split("shell:")[0]
        self.assertCountEqual(json.loads(re.search(r"fromJSON\('([^']+)'\)", condition)[1]), DIGESTS)
        self.assertIn("prepare_gfx942.py", workflow)
        for sample, digest in DIGESTS.items():
            with self.subTest(sample=sample), tempfile.TemporaryDirectory() as tmp:
                folder = Path(tmp)
                env = folder / "env"
                asset = f"{sample}-10.2-gfx942.tar.gz"
                readme = (ROOT / f"amd/benchmarks/{sample}/README.md").read_text()
                self.assertIn(digest, readme)
                release = release_url(sample)
                self.assertIn(release, readme)
                self.assertIn(asset, readme)
                (folder / asset).write_bytes(b"fixture")
                with patch("prepare_gfx942.subprocess.run") as run:
                    with self.assertRaisesRegex(ValueError, "SHA256"):
                        prepare(sample, folder, env)
                    self.assertEqual(run.call_count, 1)
                    self.assertEqual(run.call_args.args[0][-1], f"{release}/{asset}")
                    self.assertFalse(env.exists())
                    with patch.dict(DIGESTS, {sample: hashlib.sha256(b"fixture").hexdigest()}):
                        prepare(sample, folder, env)
                    run.assert_called_with(["tar", "-xzf", folder / asset, "-C", folder / "gfx942"], check=True)
                self.assertEqual(env.read_text().strip(), f"{sample.upper()}_CATALOG={folder / 'gfx942'}")

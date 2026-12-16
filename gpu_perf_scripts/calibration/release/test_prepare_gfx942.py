"""Exercise the archive allowlist and failure behavior without network access."""

import hashlib
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

from prepare_gfx942 import DIGESTS, prepare, release_url

ROOT = Path(__file__).resolve().parents[3]


class ArchiveTest(unittest.TestCase):
    def test_all_downloads(self):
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

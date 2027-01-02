"""Check the pinned kernel names that replace a demangler on the workers."""
from pathlib import Path
import re
import shutil
import subprocess
import unittest
from unittest.mock import patch

from kernel_symbols import KERNEL_SYMBOLS
import workflow

ROOT = Path(__file__).resolve().parents[3]


class KernelSymbolsTest(unittest.TestCase):
    def test_every_mangled_kernel_in_the_repository_is_listed(self):
        found = set()
        for path in (ROOT/"amd").rglob("*"):
            if path.suffix in (".hsaco", ".co"):
                found.update(m.decode() for m in re.findall(rb"(_Z\w+)\.kd", path.read_bytes()))
        self.assertTrue(found)
        self.assertEqual(found - KERNEL_SYMBOLS.keys(), set(),
                         "Add these kernels to kernel_symbols.py with their c++filt output")

    def test_names_need_no_program_on_the_worker(self):
        rows = [["_Z12lud_diagonalPfii.kd", 64], ["_Z12lud_diagonalPfii", 64], ["nw_kernel1.kd", 64]]
        with patch("subprocess.run", side_effect=FileNotFoundError("c++filt")):
            self.assertEqual(workflow.kernel_names(rows), {
                "_Z12lud_diagonalPfii.kd": "lud_diagonal(float*, int, int)",
                "_Z12lud_diagonalPfii": "lud_diagonal(float*, int, int)",
                "nw_kernel1.kd": "nw_kernel1",
            })
            self.assertEqual(workflow.kernel_names([]), {})

    @unittest.skipUnless(shutil.which("c++filt"), "needs c++filt")
    def test_names_match_the_demangler(self):
        output = subprocess.run(["c++filt"], input="\n".join(KERNEL_SYMBOLS)+"\n",
                                text=True, capture_output=True, check=True).stdout
        self.assertEqual(list(KERNEL_SYMBOLS.values()), output.splitlines())


if __name__ == "__main__":
    unittest.main()

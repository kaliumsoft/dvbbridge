import os
from pathlib import Path
import subprocess
import tempfile
import unittest


class InstallTest(unittest.TestCase):
    def test_staging_preserves_configuration_and_state(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            binary = root / "binary"
            binary.write_bytes(b"test binary")
            config = root / "etc/dvbbridge/dvbbridge.cfg"
            config.parent.mkdir(parents=True)
            config.write_text("country = GB\n")
            state = root / "var/lib/dvbbridge/state.json"
            state.parent.mkdir(parents=True)
            state.write_text("{}")
            env = dict(os.environ, BIN=str(binary), DESTDIR=str(root))
            for _ in range(2):
                subprocess.run(["./install.sh"], env=env, check=True)
            installed = root / "usr/local/bin/dvbbridge"
            self.assertEqual(installed.read_bytes(), binary.read_bytes())
            self.assertEqual(installed.stat().st_mode & 0o777, 0o755)
            self.assertEqual(config.read_text(), "country = GB\n")
            self.assertEqual(state.read_text(), "{}")
            self.assertEqual(
                (root / "etc/systemd/system/dvbbridge.service").read_bytes(),
                Path("dvbbridge.service").read_bytes(),
            )

    def test_missing_binary_fails_before_installing(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            env = dict(os.environ, BIN=str(root / "missing"), DESTDIR=str(root))
            result = subprocess.run(["./install.sh"], env=env, capture_output=True)
            self.assertNotEqual(result.returncode, 0)
            self.assertFalse((root / "usr").exists())


if __name__ == "__main__":
    unittest.main()

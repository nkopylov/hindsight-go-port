"""dotenv.* oracle functions: the .env lookup of Hindsight's entry points."""

import os
import tempfile

from oracle_fns import _arg, _hs, fn


@fn("dotenv.load")
def _load(a):
    """text: the .env in the parent of the working directory; env: the whole environment before.
    Returns the environment after config.load_dotenv_for_entrypoint()."""
    config = _hs("config")
    before, cwd = dict(os.environ), os.getcwd()
    with tempfile.TemporaryDirectory() as root:
        os.mkdir(os.path.join(root, "cwd"))
        with open(os.path.join(root, ".env"), "wb") as f:
            f.write(_arg(a, "text", str).encode())
        try:
            os.environ.clear()
            os.environ.update(_arg(a, "env", dict))
            os.chdir(os.path.join(root, "cwd"))
            config.load_dotenv_for_entrypoint()
            return dict(os.environ)
        finally:
            os.chdir(cwd)
            os.environ.clear()
            os.environ.update(before)

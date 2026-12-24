"""signin.* oracle functions: the sign-in commands of cmd/hindsight-admin.

signin.run runs {"argv": ["chatgpt" | "cloud" | "xai-oauth", ...]} with the environment "env" and the home directory
"home". Every request that leaves loopback goes to "url" instead, with its real URL in X-Recorded-Url, and a link for the
browser is posted to "url"/browser. The result is the exit code and what was printed.
"""

import asyncio
import contextlib
import io
import os
import pathlib
import re
import threading
import urllib.request
import webbrowser

from oracle_fns import _arg, _hs, fn

_MODULES = {"chatgpt": "chatgpt_auth", "cloud": "cloud_auth", "xai-oauth": "xai_oauth_auth"}
_LINK = re.compile(r"https://\S+[?&]state=\S+")


@fn("signin.run")
def run(a):
    import aiohttp

    argv, home, url = _arg(a, "argv", list), pathlib.Path(_arg(a, "home", str)), _arg(a, "url", str)
    env = {**_arg(a, "env", dict), "HOME": str(home)}
    module, cfg = _hs("engine.providers." + _MODULES[argv[0]]), _hs("config")
    request = aiohttp.ClientSession._request

    async def redirected(self, method, target, **kw):
        kw["headers"] = {**(kw.get("headers") or {}), "X-Recorded-Url": str(target)}
        return await request(self, method, url, **kw)

    def browse(link):
        threading.Thread(target=urllib.request.urlopen, args=(url + "/browser", link.encode())).start()
        return True

    class Terminal(io.StringIO):
        def write(self, text):
            if "--no-browser" in argv and (link := _LINK.search(text)):
                browse(link.group())
            return super().write(text)

    async def sleep(seconds, *_):
        await real_sleep(min(seconds, 0.01))

    real_sleep = asyncio.sleep
    saved = dict(os.environ), cfg._config_cache, webbrowser.open, getattr(module, "HOME", None)
    out, err = Terminal(), io.StringIO()
    os.environ.clear()
    os.environ.update(env)
    try:
        cfg._config_cache = None
        aiohttp.ClientSession._request, webbrowser.open, asyncio.sleep = redirected, browse, sleep
        if argv[0] == "cloud":
            module.HOME = home / ".hindsight" / "cloud"
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            code = module.main(argv[1:])
    finally:
        aiohttp.ClientSession._request, asyncio.sleep = request, real_sleep
        os.environ.clear()
        os.environ.update(saved[0])
        cfg._config_cache, webbrowser.open = saved[1], saved[2]
        if argv[0] == "cloud":
            module.HOME = saved[3]
    return {"exit": code, "out": out.getvalue(), "err": err.getvalue()}


@fn("signin.lock")
def lock(a):
    """Take the lock of the credential file "store", wait up to "timeout" seconds for it and hold it for "hold" seconds."""
    store = pathlib.Path(_arg(a, "store", str))

    async def go():
        async with _hs("engine.providers.oauth_store_lock").oauth_store_lock(store, timeout_seconds=_arg(a, "timeout", int), label="test store"):
            store.with_suffix(".held").touch()
            await asyncio.sleep(_arg(a, "hold", int))
            store.with_suffix(".held").unlink()

    asyncio.run(go())
    return True


def seeds():
    return []

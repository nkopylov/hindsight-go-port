"""webhooks.* url_guard oracle functions beyond ns_phase4's (plan P4.14): the host-literal check, the
literal parsers it uses, allowlist membership and resolve_and_validate over a faked DNS answer.
"""

import asyncio
import ipaddress
import socket

from oracle_fns import _arg, _hs, fn


def _guard():
    return _hs("webhooks.url_guard")


def _allowlist(a):
    return _guard().parse_allowlist(_arg(a, "allowlist", list, []))


@fn("webhooks.validate_host_literal")
def _validate_host_literal(a):
    _guard()._validate_host_literal(_arg(a, "host", str), _allowlist(a))
    return None


@fn("webhooks.as_ip")
def _as_ip(a):
    ip = _guard()._as_ip(_arg(a, "host", str))
    return None if ip is None else str(ip)


@fn("webhooks.inet_aton")
def _inet_aton(a):
    try:
        return str(ipaddress.IPv4Address(socket.inet_aton(_arg(a, "host", str))))
    except OSError:
        return None


@fn("webhooks.allows")
def _allows(a):
    al = _allowlist(a)
    ip = a.get("ip")
    return {"host": al.allows_host(_arg(a, "host", str, "")),
            "ip": None if ip is None else al.allows_ip(ipaddress.ip_address(ip))}


@fn("webhooks.resolve_and_validate")
def _resolve_and_validate(a):
    """answers: the getaddrinfo answer as a list of IP strings, or null for a resolution failure."""
    answers = _arg(a, "answers", list, None) if a.get("answers") is not None else None
    host = _arg(a, "host", str)

    async def run():
        async def fake_getaddrinfo(h, port, *, family=0, type=0, proto=0, flags=0):
            if answers is None:
                raise socket.gaierror(socket.EAI_NONAME, "not found")
            infos = []
            for ip in answers:
                fam = socket.AF_INET6 if ":" in ip else socket.AF_INET
                sockaddr = (ip, port, 0, 0) if fam == socket.AF_INET6 else (ip, port)
                infos.append((fam, socket.SOCK_STREAM, 6, "", sockaddr))
            return infos

        asyncio.get_running_loop().getaddrinfo = fake_getaddrinfo
        return await _guard().resolve_and_validate(host, 80, _allowlist(a))

    return asyncio.run(run())


def seeds():
    return [
        ("webhooks.validate_host_literal", {"host": "0x7f.1"}, "WebhookURLError"),
        ("webhooks.validate_host_literal", {"host": "example.com"}, "ok"),
        ("webhooks.as_ip", {"host": "[::ffff:127.0.0.1]"}, "ok"),
        ("webhooks.inet_aton", {"host": "127.1"}, "ok"),
        ("webhooks.allows", {"allowlist": ["10.0.0.0/8", "Hook.Internal"], "host": "HOOK.internal", "ip": "10.1.1.1"},
         "ok"),
        ("webhooks.resolve_and_validate", {"host": "rebind.test", "answers": ["93.184.216.34", "169.254.169.254"]},
         "WebhookURLError"),
        ("webhooks.resolve_and_validate", {"host": "nowhere.test", "answers": None}, "WebhookURLError"),
        ("webhooks.resolve_and_validate", {"host": "hook.test", "answers": ["93.184.216.34", "93.184.216.34"]}, "ok"),
    ]

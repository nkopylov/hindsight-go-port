"""Write supabase.json: what Hindsight's supabase-tenant extension answers for settings and tokens.

Run with Hindsight 1.4.1's Python and PYTHONPATH=<reference>/hindsight-extensions/supabase-tenant. The keys are made
for this run and thrown away."""

import asyncio
import base64
import datetime
import hashlib
import hmac
import json
import pathlib

import jwt
import jwt.api_jwt
from aiohttp import web
from aiohttp.test_utils import TestServer
from cryptography.hazmat.primitives import hashes
from cryptography.hazmat.primitives.asymmetric import ec, padding, rsa
from cryptography.hazmat.primitives.asymmetric.utils import decode_dss_signature
from hindsight_api.models import RequestContext
from hindsight_ext_supabase_tenant import SupabaseTenantExtension

NOW = 1_800_000_000
UUID = "a1b2c3d4-e5f6-7890-abcd-ef1234567890"
URL = "https://test.supabase.co"
CONFIGS = [
    {},
    {"supabase_url": ""},
    {"supabase_url": "/"},
    {"supabase_url": URL},
    {"supabase_url": URL + "///", "schema_prefix": "Team_1"},
    {"supabase_url": URL, "schema_prefix": ""},
    {"supabase_url": URL, "schema_prefix": "1a"},
    {"supabase_url": URL, "schema_prefix": "a-b"},
    {"supabase_url": URL, "schema_prefix": "a;drop schema public"},
]


class Clock(datetime.datetime):
    @classmethod
    def now(cls, tz=None):
        return datetime.datetime.fromtimestamp(NOW + 0.5, tz)


jwt.api_jwt.datetime = Clock


class Context:
    async def run_migration(self, schema):
        pass


RSA = rsa.generate_private_key(public_exponent=65537, key_size=2048)
RSA2 = rsa.generate_private_key(public_exponent=65537, key_size=2048)
EC = ec.generate_private_key(ec.SECP256R1())
EC2 = ec.generate_private_key(ec.SECP256R1())


def b64(b):
    return base64.urlsafe_b64encode(b).rstrip(b"=").decode()


def jwk(key, kid, **more):
    alg = jwt.algorithms.RSAAlgorithm if isinstance(key, rsa.RSAPrivateKey) else jwt.algorithms.ECAlgorithm
    d = json.loads(alg.to_jwk(key.public_key()))
    return {**{k: v for k, v in d.items() if k != "key_ops"}, "kid": kid, **more}


KEYS = [
    jwk(RSA, "rsa", alg="RS256", use="sig"),
    jwk(EC, "ec", alg="ES256", use="sig"),
    jwk(EC2, "ec-no-alg"),
    {k: v for k, v in jwk(RSA2, "x").items() if k != "kid"},
]


def sign(key, data, digest=hashes.SHA256()):
    if isinstance(key, rsa.RSAPrivateKey):
        return key.sign(data, padding.PKCS1v15(), digest)
    if isinstance(key, bytes):
        return hmac.new(key, data, hashlib.sha256).digest()
    r, s = decode_dss_signature(key.sign(data, ec.ECDSA(digest)))
    return r.to_bytes(32, "big") + s.to_bytes(32, "big")


GOOD = {"sub": UUID, "aud": "authenticated", "iss": URL + "/auth/v1", "exp": NOW + 3600, "iat": NOW, "role": "authenticated"}


def token(claims=None, header=None, key=RSA, raw_claims=None, raw_header=None, signature=None):
    h = {"alg": "ES256" if isinstance(key, ec.EllipticCurvePrivateKey) else "RS256", "typ": "JWT"}
    h["kid"] = "ec" if isinstance(key, ec.EllipticCurvePrivateKey) else "rsa"
    h = {k: v for k, v in {**h, **(header or {})}.items() if v is not ...}
    c = {k: v for k, v in {**GOOD, **(claims or {})}.items() if v is not ...}
    head = b64(raw_header if raw_header is not None else json.dumps(h).encode())
    body = b64(raw_claims if raw_claims is not None else json.dumps(c).encode())
    data = f"{head}.{body}"
    return f"{data}.{b64(sign(key, data.encode()) if signature is None else signature)}"


def tokens():
    t = {"no key": None, "empty": "", "short": "a.b.c", "19": "x" * 19, "20": "x" * 20}
    t["good rsa"], t["good ec"] = token(), token(key=EC)
    t["ec without alg"] = token(key=EC2, header={"kid": "ec-no-alg"})
    t["wrong rsa key"], t["wrong ec key"] = token(key=RSA2), token(key=EC2)
    t["unknown kid"] = token(header={"kid": "other"})
    for name, kid in [("no", ...), ("empty", ""), ("null", None), ("number", 1)]:
        t[f"kid {name}"] = token(header={"kid": kid})
    for alg in ["none", "None", "HS256", "RS512", "PS256", "ES384", "rs256", "", None, 5, ["RS256"], ...]:
        t[f"alg {alg}"] = token(header={"alg": alg})
    t["alg ES256 with rsa"] = token(header={"alg": "ES256"})
    t["alg RS256 with ec"] = token(key=EC, header={"alg": "RS256"})
    t["none unsigned"] = token(header={"alg": "none"}, signature=b"")
    pem = RSA.public_key().public_bytes(*[jwt.algorithms.Encoding.PEM, jwt.algorithms.PublicFormat.SubjectPublicKeyInfo])
    t["hmac with the public key"] = token(header={"alg": "HS256"}, key=pem)
    for name, crit in [("empty", []), ("text", "b64"), ("number", [1]), ("unknown", ["exp"]), ("missing", ["b64"])]:
        t[f"crit {name}"] = token(header={"crit": crit})
    t["b64 true in crit"] = token(header={"crit": ["b64"], "b64": True})
    good = token()
    h, c, s = good.split(".")
    t["b64 false"] = token(header={"crit": ["b64"], "b64": False})
    t["no signature"], t["empty signature"] = f"{h}.{c}", f"{h}.{c}."
    t["four parts"], t["changed signature"] = good + ".x", f"{h}.{c}.{'B' if s[0] == 'A' else 'A'}{s[1:]}"
    t["short ec signature"] = token(key=EC, signature=b"\1" * 63)
    t["zero ec signature"] = token(key=EC, signature=b"\0" * 64)
    t["der ec signature"] = token(key=EC, signature=EC.sign(b"x", ec.ECDSA(hashes.SHA256())))
    t["padded signature"], t["overpadded"] = f"{h}.{c}.{s}==", f"{h}.{c}.{s}==="
    t["one ="], t["newline"], t["space"] = f"{h}.{c}.{s}=", good + "\n", " " + good
    last = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
    t["other spelling"] = f"{h}.{c}.{s[:-1]}{last[last.index(s[-1]) + 1]}"
    t["claims swapped"] = f"{h}.{token({'sub': UUID[::-1]}).split('.')[1]}.{s}"
    for name, raw in [("text", b'"a"'), ("list", b"[]"), ("broken", b"{"), ("empty", b""), ("not utf-8", b'{"a":"\xff"}')]:
        t[f"claims {name}"], t[f"header {name}"] = token(raw_claims=raw), token(raw_header=raw)
    t["claim twice"] = token(raw_claims=json.dumps(GOOD)[:-1].encode() + b',"sub":"x"}')
    for name, claims in {
        "no sub": {"sub": ...}, "empty sub": {"sub": ""}, "null sub": {"sub": None}, "number sub": {"sub": 1},
        "sub not a uuid": {"sub": "x; drop schema public"}, "sub without hyphens": {"sub": UUID.replace("-", "")},
        "sub with a space": {"sub": UUID + " "},
        "no aud": {"aud": ...}, "null aud": {"aud": None}, "empty aud": {"aud": ""}, "empty aud list": {"aud": []},
        "other aud": {"aud": "anon"}, "aud list": {"aud": ["x", "authenticated"]}, "aud list with a number": {"aud": [1, "authenticated"]},
        "aud object": {"aud": {"authenticated": 1}}, "aud list without": {"aud": ["x"]}, "aud number": {"aud": 7},
        "no iss": {"iss": ...}, "null iss": {"iss": None}, "other iss": {"iss": "https://evil.supabase.co/auth/v1"},
        "iss slash": {"iss": URL + "/auth/v1/"}, "iss list": {"iss": [URL + "/auth/v1"]},
        "expired": {"exp": NOW}, "ends now": {"exp": NOW + 1}, "no exp": {"exp": ...}, "null exp": {"exp": None},
        "text exp": {"exp": "soon"}, "exp in text": {"exp": str(NOW + 9)}, "old exp in text": {"exp": str(NOW - 9)},
        "float exp": {"exp": NOW + 0.9}, "huge exp": {"exp": 10**40}, "true exp": {"exp": True}, "inf exp": {"exp": float("inf")},
        "nan exp": {"exp": float("nan")}, "float exp ok": {"exp": NOW + 1.2},
        "future iat": {"iat": NOW + 1}, "text iat": {"iat": "x"}, "null iat": {"iat": None}, "no iat": {"iat": ...},
        "future nbf": {"nbf": NOW + 1}, "past nbf": {"nbf": NOW}, "text nbf": {"nbf": "x"},
        "jti": {"jti": "x"}, "number jti": {"jti": 1}, "null jti": {"jti": None},
        "expired and other aud": {"exp": 1, "aud": "x"}, "other iss and aud": {"iss": "x", "aud": "x"},
    }.items():
        t[name] = token(claims)
    return t


USERS = {  # what /auth/v1/user answers, by token
    "legacy-good-token-000001": (200, {"id": UUID}),
    "legacy-401-token-0000001": (401, {}),
    "legacy-403-token-0000001": (403, {}),
    "legacy-500-token-0000001": (500, {}),
    "legacy-no-id-token-00001": (200, {}),
    "legacy-null-id-token-001": (200, {"id": None}),
    "legacy-bad-id-token-0001": (200, {"id": "x"}),
}


async def answer(ext, value):
    try:
        return [(await ext.authenticate(RequestContext(api_key=value))).schema_name]
    except Exception as e:
        return str(e)


async def supabase(keys):
    seen = []

    async def handle(request):
        seen.append([request.path, request.headers.get("apikey"), request.headers.get("Authorization")])
        if request.path.endswith("jwks.json"):
            return web.json_response({"keys": keys}) if keys is not None else web.Response(status=500)
        if request.path.endswith("health"):
            return web.json_response({})
        status, body = USERS[request.headers["Authorization"].removeprefix("Bearer ")]
        return web.json_response(body, status=status)

    app = web.Application()
    app.router.add_route("*", "/{tail:.*}", handle)
    server = TestServer(app)
    await server.start_server()
    return server, seen


async def main():
    out = {"now": NOW + 0.5, "url": URL, "keys": KEYS, "users": USERS, "configs": [], "starts": [], "tokens": [], "legacy": []}
    for c in CONFIGS:
        try:
            ext = SupabaseTenantExtension(c)
            out["configs"].append({"config": c, "url": ext.supabase_url, "prefix": ext.schema_prefix})
        except Exception as e:
            out["configs"].append({"config": c, "error": str(e)})
    for keys in (KEYS, [], None):
        for service in (None, "", "service"):
            server, seen = await supabase(keys)
            ext = SupabaseTenantExtension({"supabase_url": str(server.make_url("")), "supabase_service_key": service})
            ext.set_context(Context())
            case = {"keys": None if keys is None else len(keys), "service": service, "error": None}
            try:
                await ext.on_startup()
                case["local"] = ext._use_jwks
            except Exception as e:
                case["error"] = str(e)
            case["requests"] = list(seen)
            out["starts"].append(case)
            if keys and service is None:
                ext.supabase_url = URL
                for name, value in tokens().items():
                    out["tokens"].append({"name": name, "token": value, "answer": await answer(ext, value)})
            if keys == [] and service:
                for value in USERS:
                    out["legacy"].append({"token": value, "answer": await answer(ext, value)})
                out["legacy_request"] = seen[-1]
            await ext.on_shutdown()
            await server.close()
    pathlib.Path(__file__).with_name("supabase.json").write_text(json.dumps(out, ensure_ascii=False, indent=1) + "\n")


asyncio.run(main())

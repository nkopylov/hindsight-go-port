"""Records what the azure-identity of the original's uv.lock (1.27.1) asks for a token and how it fails.

Run it in an environment with azure-identity==1.27.1 and aiohttp: python tools/goldens/azure_entra.py
It writes testdata/azureauth/cases.json. THUMBPRINT there stands for that of the certificate, made for each run.
"""

import asyncio
import base64
import datetime
import json
import os
import pathlib
import stat
import tempfile
import urllib.parse

from azure.core.exceptions import ServiceRequestError
from azure.core.pipeline.transport import AioHttpTransport, AsyncHttpResponse
from azure.identity import _version
from azure.identity.aio import DefaultAzureCredential

OUT = pathlib.Path(__file__).resolve().parents[2] / "testdata/azureauth"
SCOPE = "https://cognitiveservices.azure.com/.default"
SP = {"AZURE_TENANT_ID": "tid", "AZURE_CLIENT_ID": "cid"}
IN_AN_HOUR = {"access_token": "token-1", "expires_in": 3599, "token_type": "Bearer"}
MSI = {"access_token": "token-1", "expires_in": "3599", "expires_on": "4102444800", "resource": "https://cognitiveservices.azure.com", "token_type": "Bearer"}
DENIED = {"error": "invalid_client", "error_description": "AADSTS7000215: Invalid client secret provided."}


def ok(body):
    return {"status": 200, "body": body}


# answers: what the network gives, in order; null is no connection. az: exit status, standard output and error of the Azure CLI.
CASES = {
    "secret": {"env": {**SP, "AZURE_CLIENT_SECRET": "s&"}, "answers": [ok(IN_AN_HOUR)]},
    "secret-other-cloud": {"env": {**SP, "AZURE_CLIENT_SECRET": "s", "AZURE_AUTHORITY_HOST": "login.microsoftonline.us/"}, "answers": [ok(IN_AN_HOUR)]},
    "secret-denied": {"env": {**SP, "AZURE_CLIENT_SECRET": "s"}, "answers": [{"status": 401, "body": DENIED}]},
    "secret-before-certificate": {"env": {**SP, "AZURE_CLIENT_SECRET": "s", "AZURE_CLIENT_CERTIFICATE_PATH": "PEM"}, "answers": [ok(IN_AN_HOUR)]},
    "certificate": {"env": {**SP, "AZURE_CLIENT_CERTIFICATE_PATH": "PEM"}, "answers": [ok(IN_AN_HOUR)]},
    "certificate-chain": {"env": {**SP, "AZURE_CLIENT_CERTIFICATE_PATH": "PEM", "AZURE_CLIENT_SEND_CERTIFICATE_CHAIN": "true"}, "answers": [ok(IN_AN_HOUR)]},
    "workload": {"env": {**SP, "AZURE_FEDERATED_TOKEN_FILE": "TOKEN"}, "answers": [ok(IN_AN_HOUR)]},
    "workload-denied": {"env": {**SP, "AZURE_FEDERATED_TOKEN_FILE": "TOKEN"}, "answers": [{"status": 400, "body": DENIED}]},
    "app-service": {"env": {"IDENTITY_ENDPOINT": "http://127.0.0.1:41/msi/token", "IDENTITY_HEADER": "h"}, "answers": [ok(MSI)]},
    "app-service-client": {"env": {"IDENTITY_ENDPOINT": "http://127.0.0.1:41/msi/token", "IDENTITY_HEADER": "h", "AZURE_CLIENT_ID": "cid"},
                           "answers": [ok(MSI)]},
    "imds": {"env": {}, "answers": [{"status": 400, "body": {"error": "bad_request_102"}}, ok(MSI)]},
    "imds-client": {"env": {"AZURE_CLIENT_ID": "cid"}, "answers": [{"status": 400, "body": {"error": "bad_request_102"}}, ok(MSI)]},
    "imds-only": {"env": {"AZURE_TOKEN_CREDENTIALS": "ManagedIdentityCredential"}, "answers": [ok(MSI)]},
    "imds-host": {"env": {"AZURE_POD_IDENTITY_AUTHORITY_HOST": "http://10.0.0.1/"}, "answers": [ok(MSI)]},
    "imds-no-identity": {"env": {"AZURE_TOKEN_CREDENTIALS": "prod"},
                         "answers": [{"status": 400, "body": {}}, {"status": 400, "body": {"error": "invalid_request", "error_description": "Identity not found"}}]},
    "nothing": {"env": {"AZURE_TOKEN_CREDENTIALS": "prod"}, "answers": [None]},
    "az": {"env": {}, "answers": [None], "az": [0, '{"accessToken": "token-az", "expiresOn": "2100-01-01 00:00:00.000000", "expires_on": 4102444800}', ""]},
    "az-old": {"env": {"AZURE_TOKEN_CREDENTIALS": "dev"}, "answers": [], "az": [0, '{"accessToken": "token-az", "expiresOn": "2100-01-01 00:00:00.000000"}', ""]},
    "az-logged-out": {"env": {"AZURE_TOKEN_CREDENTIALS": "AzureCliCredential"}, "answers": [], "az": [1, "", "ERROR: Please run 'az login' to setup account."]},
    "az-fails": {"env": {"AZURE_TOKEN_CREDENTIALS": "AzureCliCredential"}, "answers": [], "az": [1, "", "ERROR: AADSTS50173: expired, az login"]},
    "az-missing": {"env": {"AZURE_TOKEN_CREDENTIALS": "AzureCliCredential"}, "answers": []},
    "bad-choice": {"env": {"AZURE_TOKEN_CREDENTIALS": "zz"}, "answers": []},
}


class Response(AsyncHttpResponse):
    def __init__(self, request, answer):
        super().__init__(request, None)
        self.status_code = answer["status"]
        self.headers = {"Content-Type": "application/json"}
        self.reason = "reason"
        self.content_type = "application/json"
        self._body = json.dumps(answer["body"]).encode()

    def body(self):
        return self._body

    async def load_body(self):
        pass


def decode(jwt):
    head, claims, _ = jwt.split(".")
    head, claims = (json.loads(base64.urlsafe_b64decode(p + "=" * (-len(p) % 4))) for p in (head, claims))
    claims["life"] = claims.pop("exp") - claims.pop("nbf")
    claims["jti"] = len(claims["jti"])
    assert head["x5t#S256"] == THUMBPRINT
    head["x5t#S256"] = "THUMBPRINT"
    return {"header": head, "claims": claims}


def run(case, tmp):
    seen, answers = [], list(case["answers"])

    class Transport(AioHttpTransport):
        async def send(self, request, **config):
            headers = {k.lower(): v for k, v in request.headers.items()}
            q = {"method": request.method, "url": request.url,
                 "headers": {k: headers[k] for k in ("metadata", "x-identity-header", "content-type") if k in headers}}
            if request.data:
                data = request.data if isinstance(request.data, dict) else dict(urllib.parse.parse_qsl(request.data))
                if "PEM" in case["env"].values() and "client_assertion" in data:
                    data = {**data, "client_assertion": decode(data["client_assertion"])}
                q["form"] = data
            seen.append(q)
            answer = answers.pop(0)
            if answer is None:
                raise ServiceRequestError("no route")
            return Response(request, answer)

    token = pathlib.Path(tmp, "token")
    token.write_text("jwt-k8s")
    pathlib.Path(tmp, "client.pem").write_bytes(PEM)
    bin_dir = pathlib.Path(tmp, "bin")
    bin_dir.mkdir()
    if "az" in case:
        code, out, err = case["az"]
        for name, text in (("out", out), ("err", err)):
            pathlib.Path(tmp, name).write_text(text)
        az = bin_dir / "az"
        az.write_text(f'#!/bin/sh\necho "$@|$PWD|$AZURE_CORE_NO_COLOR" > {tmp}/args\n/bin/cat {tmp}/out\n/bin/cat {tmp}/err >&2\nexit {code}\n')
        az.chmod(az.stat().st_mode | stat.S_IXUSR)
    for name in [n for n in os.environ if n.startswith(("AZURE_", "IDENTITY_", "MSI_", "IMDS_"))]:
        del os.environ[name]
    env = {k: {"PEM": str(pathlib.Path(tmp, "client.pem")), "TOKEN": str(token)}.get(v, v) for k, v in case["env"].items()}
    os.environ.update({**env, "HOME": tmp, "PATH": str(bin_dir)})
    result = {}

    async def ask():
        credential = DefaultAzureCredential(transport=Transport())
        result["token"] = (await credential.get_token(SCOPE)).token
        await credential.get_token(SCOPE) if "az" not in case else None

    try:
        asyncio.run(ask())
    except Exception as e:
        result["error"] = {"class": type(e).__name__, "text": str(e)}
    args = pathlib.Path(tmp, "args")
    if args.exists():
        result["az_call"] = args.read_text().strip()
    return {**case, "requests": seen, **result}


def certificate():
    from cryptography import x509
    from cryptography.hazmat.primitives import hashes, serialization
    from cryptography.hazmat.primitives.asymmetric import rsa

    key = rsa.generate_private_key(public_exponent=65537, key_size=2048)
    name = x509.Name([x509.NameAttribute(x509.NameOID.COMMON_NAME, "test")])
    start = datetime.datetime(2026, 1, 1)
    cert = (x509.CertificateBuilder().subject_name(name).issuer_name(name).public_key(key.public_key()).serial_number(1)
            .not_valid_before(start).not_valid_after(start + datetime.timedelta(days=36500)).sign(key, hashes.SHA256()))
    pem = serialization.Encoding.PEM
    print_ = base64.urlsafe_b64encode(cert.fingerprint(hashes.SHA256())).decode()
    return key.private_bytes(pem, serialization.PrivateFormat.PKCS8, serialization.NoEncryption()) + cert.public_bytes(pem), print_


assert _version.VERSION == "1.27.1", _version.VERSION
PEM, THUMBPRINT = certificate()
results = {}
for name, case in CASES.items():
    with tempfile.TemporaryDirectory() as tmp:
        results[name] = json.loads(json.dumps(run(case, tmp)).replace(tmp, "TMP"))
(OUT / "cases.json").write_text(json.dumps(results, indent=1, ensure_ascii=False) + "\n")

"""Translate HindsightConfig._read_env of the reference venv into internal/config/fields.gen.go.

Run by tools/configscan/main.go with $HS_REF_PY: scan.py <dropped.tsv>; Go source on stdout.
Each field's from-env expression is compiled to a Go expression over the parser helpers in
internal/config/parse.go. An expression outside the supported subset becomes a call to a
hand-written custom<Field>(p) method, unless dropped.tsv lists the field.
"""

import ast
import dataclasses
import json
import math
import sys

from hindsight_api import config as C

HC = C.HindsightConfig


class Unsupported(Exception):
    pass


S, OS, I, OI, F, OF, B, OB, J, L, OL, M, N, PM, RM, LM, LS = "S OS I OI F OF B OB J L OL M N PM RM LM LS".split()
GO_TYPE = {
    S: "string",
    OS: "*string",
    I: "int",
    OI: "*int",
    F: "float64",
    OF: "*float64",
    B: "bool",
    OB: "*bool",
    J: "JSON",
    L: "[]string",
    OL: "*[]string",
    M: "map[string]int",
    PM: "BankPriority",
    RM: "[]RerankMember",
    LM: "[]LLMMember",
    LS: "*LLMStrategy",
}


def go_name(field):
    parts = field.split("_")
    out = []
    for part in parts:
        up = part.upper()
        out.append(up if up in ("ID", "URL", "LLM", "API", "MCP", "KB", "DB", "HTTP", "JSON", "TTL", "VLM", "MM") else part[:1].upper() + part[1:])
    return "".join(out)


def go_str(s):
    return json.dumps(s, ensure_ascii=False)


def go_float(x):
    if math.isinf(x):
        return "math.Inf(1)" if x > 0 else "math.Inf(-1)"
    r = repr(float(x))
    return r if any(ch in r for ch in ".en") else r + ".0"


def literal(v):
    """A Python constant as (go expr, type)."""
    if v is None:
        return "nil", N
    if isinstance(v, bool):
        return ("true" if v else "false"), B
    if isinstance(v, int):
        return str(v), I
    if isinstance(v, float):
        return go_float(v), F
    if isinstance(v, str):
        return go_str(v), S
    raise Unsupported(f"constant {v!r}")


def const_value(node):
    if isinstance(node, ast.Constant):
        return node.value
    if isinstance(node, ast.Name) and hasattr(C, node.id) and not callable(getattr(C, node.id)):
        return getattr(C, node.id)
    if isinstance(node, ast.Tuple):
        return tuple(const_value(e) for e in node.elts)
    if isinstance(node, ast.Call) and isinstance(node.func, ast.Name) and node.func.id == "frozenset" and len(node.args) == 1:
        return frozenset(const_value(node.args[0]))
    if isinstance(node, ast.Set):
        return {const_value(e) for e in node.elts}
    raise Unsupported(ast.unparse(node))


def env_name(node):
    v = const_value(node)
    if not isinstance(v, str):
        raise Unsupported(f"env name {ast.unparse(node)}")
    return v


def is_getenv(node):
    f = node.func
    return (isinstance(f, ast.Attribute) and f.attr == "getenv" and isinstance(f.value, ast.Name) and f.value.id == "os") or (
        isinstance(f, ast.Name) and f.id == "getenv"
    )


def to_opt(expr, t):
    """Widen expr of type t to the optional type."""
    if t == N:
        return expr
    if t in (S, I, F, B):
        return f"ptr({expr})"
    if t == L:
        return f"ptr({expr})"
    return expr


class Tr:
    def __init__(self):
        self.envs = []

    def env(self, node):
        name = env_name(node)
        self.envs.append(name)
        return go_str(name)

    def tr(self, n):
        meth = getattr(self, "tr_" + type(n).__name__, None)
        if meth is None:
            raise Unsupported(type(n).__name__)
        return meth(n)

    def tr_Constant(self, n):
        return literal(n.value)

    def tr_Name(self, n):
        return literal(const_value(n))

    def tr_Tuple(self, n):
        return literal(const_value(n))

    def tr_Compare(self, n):
        if len(n.ops) != 1:
            raise Unsupported("chained compare")
        left, lt = self.tr(n.left)
        op, right = n.ops[0], n.comparators[0]
        if lt != S:
            raise Unsupported("compare on non-str")
        if isinstance(op, ast.Eq):
            v = const_value(right)
            return f"({left} == {go_str(v)})", B
        if isinstance(op, ast.In):
            vals = const_value(right)
            return f"inStrs({left}, {', '.join(go_str(v) for v in vals)})", B
        raise Unsupported("compare op")

    def tr_BinOp(self, n):
        left, lt = self.tr(n.left)
        right, rt = self.tr(n.right)
        if isinstance(n.op, ast.Div) and lt == F and rt in (I, F):
            return f"({left} / float64({right}))", F
        raise Unsupported("binop")

    def tr_BoolOp(self, n):
        if not isinstance(n.op, ast.Or):
            raise Unsupported("and")
        acc, at = self.tr(n.values[0])
        for v in n.values[1:]:
            e, t = self.tr(v)
            acc, at = self.or_(acc, at, e, t)
        return acc, at

    def or_(self, a, at, b, bt):
        if at in (S, OS) and bt in (S, OS, N):
            a = to_opt(a, at)
            if bt == S:
                return f"orStr({a}, {b})", S
            if bt == N:
                return f"orNone({a})", OS
            return f"orOptStr({a}, {b})", OS
        if at == J and bt in (J, N):
            return f"orJSON({a}, {b if bt == J else 'nil'})", J
        if at == L and bt == N:
            return f"orNoneList({a})", OL
        if at == L and bt == J:
            return f"orListJSON({a}, {b})", J
        if at == B and bt == B:
            return f"({a} || {b})", B
        if at == OS and bt == I:
            raise Unsupported("or str/int")
        raise Unsupported(f"or {at}/{bt}")

    def tr_Attribute(self, n):
        raise Unsupported("attribute")

    def tr_ListComp(self, n):
        # [V.strip() for V in X.split(SEP) if V.strip()] and the .strip().lower() / .lower() variants
        if len(n.generators) != 1:
            raise Unsupported("listcomp")
        g = n.generators[0]
        if not isinstance(g.target, ast.Name):
            raise Unsupported("listcomp target")
        var = g.target.id
        elt = ast.unparse(n.elt)
        conds = [ast.unparse(c) for c in g.ifs]
        it = g.iter
        if (
            isinstance(it, ast.Call)
            and isinstance(it.func, ast.Attribute)
            and it.func.attr == "split"
            and len(it.args) == 1
            and conds == [f"{var}.strip()"]
        ):
            src, st = self.tr(it.func.value)
            if st != S:
                raise Unsupported("split of non-str")
            sep = go_str(const_value(it.args[0]))
            if elt == f"{var}.strip()":
                return f"splitStrip({src}, {sep})", L
            if elt == f"{var}.strip().lower()":
                return f"splitStripLower({src}, {sep})", L
        if not conds and elt == f"{var}.lower()":
            src, st = self.tr(it)
            if st == L:
                return f"lowerAll({src})", L
        raise Unsupported("listcomp shape")

    def tr_Subscript(self, n):
        raise Unsupported("subscript")

    def tr_IfExp(self, n):
        raise Unsupported("ifexp")

    def tr_Call(self, n):
        f = n.func
        if is_getenv(n):
            if n.keywords or not 1 <= len(n.args) <= 2:
                raise Unsupported("getenv args")
            e = self.env(n.args[0])
            if len(n.args) == 1:
                return f"p.env({e})", OS
            d, dt = self.tr(n.args[1])
            if dt == N:
                return f"p.env({e})", OS
            if dt == S:
                return f"p.envOr({e}, {d})", S
            raise Unsupported(f"getenv default {dt}")
        if isinstance(f, ast.Attribute) and not n.args and not n.keywords and f.attr in ("lower", "strip"):
            x, t = self.tr(f.value)
            if t != S:
                raise Unsupported(f".{f.attr} on {t}")
            return f"py{f.attr.capitalize()}({x})", S
        if not isinstance(f, ast.Name) and not (isinstance(f, ast.Attribute) and f.attr == "loads"):
            raise Unsupported("call target")
        name = f.id if isinstance(f, ast.Name) else "json.loads"
        args = n.args
        if n.keywords:
            raise Unsupported("call keywords")

        if name == "str" and len(args) == 1:
            return literal(str(const_value(args[0])))
        if name in ("int", "float") and len(args) == 1:
            a = args[0]
            if isinstance(a, ast.Call) and is_getenv(a) and len(a.args) == 2:
                d = a.args[1]
                if isinstance(d, ast.Call) and isinstance(d.func, ast.Name) and d.func.id == "str" and len(d.args) == 1:
                    dv = str(const_value(d.args[0]))
                else:
                    dv = const_value(d)
                conv = int(dv) if name == "int" else float(dv)
                e = self.env(a.args[0])
                lit = str(conv) if name == "int" else go_float(conv)
                return (f"p.intEnv({e}, {lit})", I) if name == "int" else (f"p.floatEnv({e}, {lit})", F)
            x, t = self.tr(a)
            if t != S:
                raise Unsupported(f"{name}() of {t}")
            return (f"p.pyInt({x})", I) if name == "int" else (f"p.pyFloat({x})", F)
        if name == "cast" and len(args) == 2:
            return self.tr(args[1])
        if name == "max" and len(args) == 2:
            a, at = self.tr(args[0])
            b, bt = self.tr(args[1])
            if at == I and bt == I:
                return f"max({a}, {b})", I
            raise Unsupported("max types")
        if name == "json.loads" and len(args) == 1:
            x, t = self.tr(args[0])
            if t != S:
                raise Unsupported("json.loads of non-str")
            return f"p.jsonLoads({x})", J

        def E(i):
            return self.env(args[i])

        def X(i, want):
            x, t = self.tr(args[i])
            if t == N and want in (OS, OI, OF, OB, J):
                return "nil"
            if t == want:
                return x
            if want == OS and t == S:
                return f"ptr({x})"
            if want == F and t == I:
                return f"float64({x})"
            if want == OI and t == I:
                return f"ptr({x})"
            raise Unsupported(f"{name} arg {i}: {t} want {want}")

        simple = {
            # name: (go method, arg kinds, result)
            "_parse_boolean_env": ("parseBooleanEnv", ["E", B], B),
            "_parse_non_negative_int": ("parseNonNegativeInt", ["E", OS, I], I),
            "_parse_positive_int": ("parsePositiveInt", ["E", OS, I], I),
            "_parse_optional_positive_int": ("parseOptionalPositiveInt", ["E", OS], OI),
            "_parse_optional_non_negative_int": ("parseOptionalNonNegativeInt", ["E", OS], OI),
            "_parse_non_negative_float": ("parseNonNegativeFloat", ["E", OS, F], F),
            "_parse_float_env": ("parseFloatEnv", ["E", F], F),
            "_parse_tristate_bool": ("parseTristateBool", ["E", OS], OB),
            "_env_int": ("envInt", ["E"], OI),
            "_env_int_or": ("envIntOr", ["E", OI], OI),
            "_env_float": ("envFloat", ["E"], OF),
            "_env_str_list": ("envStrList", ["E"], OL),
            "_parse_str_list": ("parseStrList", [S], L),
            "_resolve_operation_strict_schema": ("resolveOperationStrictSchema", ["E"], B),
            "_resolve_operation_temperature": ("resolveOperationTemperature", ["E", F], OF),
            "_validate_extraction_mode": ("validateExtractionMode", [S], S),
            "_validate_default_timezone": ("validateDefaultTimezone", [S], S),
            "_validate_recall_budget_function": ("validateRecallBudgetFunction", [S], S),
            "_validate_recency_decay_function": ("validateRecencyDecayFunction", [S], S),
            "_env_default_model": ("envDefaultModel", ["E"], OS),
            "_parse_bank_priority": ("parseBankPriority", [S], PM),
            "_parse_observation_scopes_env": ("parseObservationScopesEnv", [OS], J),
            "_parse_default_bank_template": ("parseDefaultBankTemplate", [OS], J),
            "admission_in_flight_for": ("admissionInFlightFor", [I, I, I], I),
        }
        if name == "_parse_optional_choice" and len(args) == 3:
            allowed = sorted(const_value(args[2]))
            return f"p.parseOptionalChoice({E(0)}, {X(1, OS)}, {', '.join(go_str(a) for a in allowed)})", OS
        if name in simple:
            meth, kinds, res = simple[name]
            if len(args) != len(kinds):
                raise Unsupported(f"{name} arity")
            parts = [E(i) if k == "E" else X(i, k) for i, k in enumerate(kinds)]
            return f"p.{meth}({', '.join(parts)})", res
        raise Unsupported(f"call {name}")


# dict[str, int] fields whose insertion order reaches SQL.
ORDERED_DICT_FIELDS = {"worker_consolidation_bank_priority": PM}


def field_type(f):
    if f.name in ORDERED_DICT_FIELDS:
        return ORDERED_DICT_FIELDS[f.name]
    t = f.type
    s = t if isinstance(t, str) else str(t).replace("typing.", "")
    table = {
        "<class 'str'>": S,
        "str": S,
        "str | None": OS,
        "<class 'int'>": I,
        "int": I,
        "int | None": OI,
        "<class 'float'>": F,
        "float": F,
        "float | None": OF,
        "<class 'bool'>": B,
        "bool": B,
        "bool | None": OB,
        "list[str]": L,
        "frozenset[str]": L,
        "list[str] | None": OL,
        "dict | None": J,
        "list | None": J,
        "dict": J,
        "list": J,
        "str | list | None": J,
        "frozenset[str]": L,
        "dict[str, int]": M,
        "dict[str, str]": J,
        "list[hindsight_api.config.RerankerMemberConfig]": RM,
        "list[hindsight_api.config.LLMMemberConfig]": LM,
        "hindsight_api.config.LLMStrategyConfig | None": LS,
    }
    if s.startswith("Literal["):
        return S
    return table.get(s)


def widen(expr, et, ft):
    """Fit an expression of type et into a field of type ft; None when it does not fit."""
    if et == ft:
        return expr
    if ft in (OS, OI, OF, OB, OL) and et in (S, I, F, B, L) and {S: OS, I: OI, F: OF, B: OB, L: OL}[et] == ft:
        return f"ptr({expr})"
    if et == N and ft in (OS, OI, OF, OB, OL, J):
        return "nil"
    if ft == J and et == L:
        return f"listJSON({expr})"
    if ft == J and et == OL:
        return f"optListJSON({expr})"
    if ft == F and et == I:
        return f"float64({expr})"
    return None


def read_env_call():
    src = open(C.__file__).read()
    tree = ast.parse(src)
    cls = next(n for n in tree.body if isinstance(n, ast.ClassDef) and n.name == "HindsightConfig")
    fn = next(n for n in cls.body if isinstance(n, ast.FunctionDef) and n.name == "_read_env")
    calls = [n for n in ast.walk(fn) if isinstance(n, ast.Call) and isinstance(n.func, ast.Name) and n.func.id == "cls"]
    assert len(calls) == 1
    return calls[0]


def expand_splat(kw):
    """The **{f'{op}_decision_model_{setting}': os.getenv(_decision_model_env(op, setting)) or None ...} splat."""
    out = []
    comp = kw.value.args[1]
    assert isinstance(comp, ast.DictComp), ast.unparse(kw.value)
    ops = C.DECISION_MODEL_OPERATIONS
    settings = const_value(comp.generators[1].iter)
    for op in ops:
        for setting in settings:
            field = f"{op}_decision_model_{setting.lower()}"
            out.append((field, C._decision_model_env(op, setting)))
    return out


EXPORTED_CONSTANTS = [
    "DEFAULT_LLM_PROVIDER",
    "DEFAULT_LLM_MODEL",
    "PROVIDER_DEFAULT_MODELS",
    "WORKER_SLOT_TYPE_DEFAULTS",
    "DEFAULT_LLM_TEMPERATURE_CONSOLIDATION",
    "DEFAULT_LLM_STRICT_SCHEMA",
    "DEFAULT_REFLECT_LLM_TIMEOUT",
    "DEFAULT_EMBEDDINGS_MAX_INPUT_TOKENS",
    "DEFAULT_RECALL_STRATEGY_BOOSTS",
    "RECALL_STRATEGY_NAMES",
    "RECALL_BOOST_LEVELS",
    "DEFAULT_RECALL_BOOST_LEVEL",
    "DEFAULT_DECISION_MODEL_PROVIDER",
    "DEFAULT_DECISION_MODEL_TIMEOUT",
    "DEFAULT_DECISION_MODEL_MAX_CONCURRENT",
    "DEFAULT_DECISION_MODEL_MAX_REQUEST_TOKENS",
    "MIN_DECISION_MODEL_MAX_REQUEST_TOKENS",
    "DECISION_MODEL_OPERATIONS",
    "DECISION_MODEL_PROVIDERS",
    "DEFAULT_MENTAL_MODEL_MIN_REFRESH_INTERVAL_SECONDS",
    "DEFAULT_MIGRATION_ISOLATION",
    "MIGRATION_ISOLATION_CHOICES",
    "_KB_MEDIA_TYPES",
    "RETAIN_EXTRACTION_MODES",
    "DEFAULT_RETAIN_EXTRACTION_MODE",
    "RECALL_BUDGET_FUNCTIONS",
    "DEFAULT_RECALL_BUDGET_FUNCTION",
    "RECENCY_DECAY_FUNCTIONS",
    "DEFAULT_RECENCY_DECAY_FUNCTION",
    "DEFAULT_DEFAULT_TIMEZONE",
    "OBSERVATION_SCOPES_MODES",
    "VALID_TEXT_SEARCH_EXTENSIONS",
    "DEFAULT_TEXT_SEARCH_EXTENSION_PG_SEARCH_FUNCTION_SCHEMA",
]


def export_constants(w):
    from hindsight_api import _vector_index

    consts = [(n, getattr(C, n)) for n in EXPORTED_CONSTANTS] + [
        ("CONFIGURABLE_EXTENSIONS", _vector_index.CONFIGURABLE_EXTENSIONS)
    ]
    for name, v in consts:
        g = go_name(name.lstrip("_").lower())
        g = "py" + g
        if isinstance(v, bool):
            w(f"const {g} = {'true' if v else 'false'}")
        elif isinstance(v, (int, float, str)):
            w(f"const {g} = {literal(v)[0]}")
        elif isinstance(v, (tuple, list)) and all(isinstance(x, str) for x in v):
            w(f"var {g} = []string{{{', '.join(go_str(x) for x in v)}}}")
        elif isinstance(v, dict) and all(isinstance(x, str) for x in v.values()):
            w(f"var {g} = map[string]string{{")
            for k in sorted(v):
                w(f"\t{go_str(k)}: {go_str(v[k])},")
            w("}")
        elif isinstance(v, dict) and all(isinstance(x, int) for x in v.values()):
            w(f"var {g} = []strInt{{")
            for k, x in v.items():
                w(f"\t{{{go_str(k)}, {x}}},")
            w("}")
        else:
            sys.exit(f"cannot export constant {name}={v!r}")
    w("")
    w("var pyDecisionModelProviderDefaults = map[string]decisionProviderDefaults{")
    for k, d in C.DECISION_MODEL_PROVIDER_DEFAULTS.items():
        mrt = "nil" if d.max_request_tokens is None else f"ptr({d.max_request_tokens})"
        base = "nil" if d.base_url is None else f"ptr({go_str(d.base_url)})"
        tok = "nil" if d.tokenizer is None else f"ptr({go_str(d.tokenizer)})"
        w(
            f"\t{go_str(k)}: {{Model: {go_str(d.model)}, BaseURL: {base}, Tokenizer: {tok}, "
            f"MaxRequestTokens: {mrt}, MaxQuestions: {'nil' if d.max_questions is None else f'ptr({d.max_questions})'}, DefaultURLFitsRequests: {'true' if d.default_url_fits_requests else 'false'}}},"
        )
    w("}")


def main():
    dropped = {}
    with open(sys.argv[1]) as fh:
        for line in fh:
            line = line.rstrip("\n")
            if not line or line.startswith("#"):
                continue
            name, reason = line.split("\t", 1)
            dropped[name] = reason
    configurable = HC._CONFIGURABLE_FIELDS
    credential = HC._CREDENTIAL_FIELDS
    bad = sorted(set(dropped) & configurable)
    if bad:
        sys.exit(f"configurable fields cannot be dropped: {bad}")
    fields = {f.name: f for f in dataclasses.fields(HC)}
    unknown = sorted(set(dropped) - set(fields))
    if unknown:
        sys.exit(f"dropped.tsv names unknown fields: {unknown}")

    call = read_env_call()
    order = []  # (field, go stmt or None, envs)
    exprs = {}
    for kw in call.keywords:
        if kw.arg is None:
            for field, env in expand_splat(kw):
                exprs[field] = (f"orNone(p.env({go_str(env)}))", OS, [env])
                order.append(field)
            continue
        order.append(kw.arg)
        t = Tr()
        try:
            e, et = t.tr(kw.value)
            exprs[kw.arg] = (e, et, t.envs)
        except Unsupported as err:
            exprs[kw.arg] = (None, str(err), [])
    missing = [n for n in fields if n not in exprs]

    stmts, custom, struct_static, struct_bank, meta = [], [], [], [], {}
    for name in order:
        f = fields.get(name)
        if f is None or name in dropped:
            continue
        ft = field_type(f)
        expr, et, envs = exprs[name]
        if ft is None:
            sys.exit(f"field {name}: unmapped type {f.type!r}; drop it or extend field_type")
        target = ("c.Bank." if name in configurable else "c.Static.") + go_name(name)
        fitted = widen(expr, et, ft) if expr is not None else None
        if fitted is None:
            custom.append(name)
            stmts.append(f"\t{target} = p.custom{go_name(name)}()")
        else:
            stmts.append(f"\t{target} = {fitted}")
        line = f"\t{go_name(name)} {GO_TYPE[ft]} `py:\"{name}\"`"
        (struct_bank if name in configurable else struct_static).append(line)
        meta[name] = (envs[0] if envs else "", ft)
    for name in missing:
        if name in dropped:
            continue
        f = fields[name]
        ft = field_type(f)
        if ft is None:
            sys.exit(f"field {name} (set outside _read_env): unmapped type {f.type!r}; drop it")
        line = f"\t{go_name(name)} {GO_TYPE[ft]} `py:\"{name}\"`"
        (struct_bank if name in configurable else struct_static).append(line)
        meta[name] = ("", ft)

    out = []
    w = out.append
    w("// Code generated by tools/configscan; DO NOT EDIT.")
    w("")
    w("package config")
    w("")
    w('import "math"')
    w("")
    w("var _ = math.Inf")
    w("")
    w("// StaticConfig holds the server-level fields: everything outside the configurable set.")
    w("type StaticConfig struct {")
    out.extend(struct_static)
    w("}")
    w("")
    w("// BankConfig holds the bank-overridable fields with their env-derived global values.")
    w("type BankConfig struct {")
    out.extend(struct_bank)
    w("}")
    w("")
    w("func (p *parser) readFields(c *Config) {")
    out.extend(stmts)
    w("}")
    w("")
    w("// Fields lists the ported fields in declaration order.")
    w("var Fields = []Field{")
    for name in fields:
        if name in meta:
            env, _ = meta[name]
            w(
                f"\t{{Name: {go_str(name)}, Env: {go_str(env)}, Configurable: {str(name in configurable).lower()}, "
                f"Credential: {str(name in credential).lower()}}},"
            )
    w("}")
    w("")
    w("// Dropped lists the fields the port does not carry (tools/configscan/dropped.tsv).")
    w("var Dropped = []string{")
    for name in fields:
        if name in dropped:
            w(f"\t{go_str(name)},")
    w("}")
    w("")
    w("// CredentialFields are never exposed or accepted through the API, sorted.")
    w("var CredentialFields = []string{")
    for name in sorted(credential):
        w(f"\t{go_str(name)},")
    w("}")
    w("")
    w("// Constants the hand-written parsers use.")
    export_constants(w)
    w("")
    w("// Env variable names.")
    w("const (")
    for k in sorted(n for n in dir(C) if n.startswith("ENV_") and isinstance(getattr(C, n), str)):
        w(f"\tenv{go_name(k[4:].lower())} = {go_str(getattr(C, k))}")
    w(")")
    w("")
    w("// CustomFields are parsed by hand-written custom<Field> methods.")
    w("var CustomFields = []string{")
    for name in custom:
        w(f"\t{go_str(name)},")
    w("}")
    sys.stdout.write("\n".join(out) + "\n")
    for name in custom:
        print(f"custom: {name}: {exprs[name][1]}", file=sys.stderr)


if __name__ == "__main__":
    main()

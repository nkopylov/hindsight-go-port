"""config.* oracle functions (internal/config, internal/configresolver, plan P1.14, P1.15)."""

from oracle_fns import _hs, fn


@fn("config.configurable_fields")
def _configurable_fields(a):
    return sorted(_hs("config").HindsightConfig.get_configurable_fields())


def seeds():
    return [("config.configurable_fields", {}, "ok")]

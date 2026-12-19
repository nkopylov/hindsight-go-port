"""obscopes.* oracle functions (internal/obscopes, internal/entitylabels, plan P1.26).

Loaded only by obscopes_server.py, so the shared registry module stays untouched.
"""

import fnmatch

from oracle_fns import _arg, _hs, fn


@fn("obscopes.fnmatchcase")
def _fnmatchcase(a):
    return fnmatch.fnmatchcase(_arg(a, "name", str), _arg(a, "pat", str))


@fn("obscopes.write_scopes_changed")
def _write_scopes_changed(a):
    c = _hs("engine.consolidation.consolidator")
    return c.write_scopes_changed(
        _arg(a, "old_tags", list), a.get("old_scopes"), _arg(a, "new_tags", list), a.get("new_scopes")
    )


@fn("obscopes.renamed")
def _renamed(a):
    me = _hs("engine.memory_engine")
    return me._renamed_scopes(a.get("scopes"), _arg(a, "old_tags", list, None), _arg(a, "new_tags", list))


@fn("obscopes.relabelled_unit_tags")
def _relabelled(a):
    el = _hs("engine.retain.entity_labels")
    return el.relabelled_unit_tags(
        _arg(a, "existing", list, None),
        _arg(a, "new_document_tags", list, None),
        _arg(a, "previous_document_tags", list, None),
        set(_arg(a, "keys", list)),
    )


@fn("obscopes.label_tag_keys")
def _label_tag_keys(a):
    el = _hs("engine.retain.entity_labels")
    return sorted(el.label_tag_keys(a.get("labels")))

package main

import (
	"fmt"
	"strings"
)

var proposalRU = map[string]string{proposalPort: "перенести", proposalDefer: "отложить", proposalSkip: "пропустить"}

func yesNo(b bool) string {
	if b {
		return "да"
	}
	return "нет"
}

func cell(s string) string {
	s = strings.ReplaceAll(s, "|", `\|`)
	return strings.ReplaceAll(s, "\n", " ")
}

func short(sha string) string {
	if len(sha) > 9 {
		return sha[:9]
	}
	return sha
}

func list(xs []string) string {
	if len(xs) == 0 {
		return "—"
	}
	return strings.Join(xs, ", ")
}

// Markdown renders the triage report.
func (a *Analysis) Markdown(m *AreaMap) string {
	var b strings.Builder
	p := func(format string, args ...any) { fmt.Fprintf(&b, format, args...) }
	rel := func(path string) string {
		if r, ok := m.Rel(path); ok {
			return r
		}
		return path
	}
	count := map[string]int{}
	for _, c := range a.Commits {
		count[c.Proposal]++
	}

	p("# upstream %s → %s\n\n", a.From.Name, a.To.Name)
	p("Сгенерировано `tools/upstreamdiff` (только чтение git). `%s` = `%s`, `%s` = `%s`. Пин промптов: `%s`.\n\n",
		a.From.Name, short(a.From.SHA), a.To.Name, short(a.To.SHA), a.PromptPin)
	p("## Сводка\n\n")
	p("| Что | Значение |\n|---|---|\n")
	p("| коммиты (сервер, плагин Hermes, openapi.json) | %d: перенести %d, отложить %d, пропустить %d |\n",
		len(a.Commits), count[proposalPort], count[proposalDefer], count[proposalSkip])
	p("| файлы `%s/**` | %d, +%d/−%d |\n", m.ServerRoot, len(a.serverFiles(m)), a.ServerAdded, a.ServerDeleted)
	p("| неизвестные файлы (нет в area-map.yaml) | %d |\n", len(a.Unknown))
	p("| новые ревизии alembic | %d |\n", len(a.NewRevisions))
	p("| голова alembic | %s → %s |\n", list(a.HeadsFrom), list(a.HeadsTo))
	p("| промпты с изменённым текстом пина | %d |\n", len(a.Prompts))
	p("| изменённые операции openapi.json | %d |\n", a.openAPIOps())
	p("| ключи config.py (env +/−, умолчания изменены) | +%d/−%d, %d |\n",
		len(a.Config.AddedEnv), len(a.Config.RemovedEnv), len(a.Config.ChangedDefault))
	p("| файлы плагина Hermes | %d |\n\n", len(a.Hermes))

	if len(a.Unknown) > 0 {
		p("## Неизвестные файлы\n\nДобавить в `harness/upstream/area-map.yaml` (`files` или `unmapped` с причиной):\n\n")
		for _, u := range a.Unknown {
			p("- `%s`\n", u)
		}
		p("\n")
	}

	p("## Ревизии alembic\n\n")
	if len(a.NewRevisions) == 0 {
		p("Новых ревизий нет.\n\n")
	} else {
		p("| Ревизия | down_revision | Файл | Область | Предложение |\n|---|---|---|---|---|\n")
		for _, r := range a.NewRevisions {
			note := "перенести: SQL наложения (P6.20)"
			if r.Note != "" {
				note = "перенести: " + r.Note
			}
			p("| `%s` | %s | `%s` | %s | %s |\n", r.ID, list(r.Down), rel(r.File), r.Area, note)
		}
		p("\n")
	}
	if len(a.RemovedRevs) > 0 {
		p("Удалённые ревизии: %s.\n\n", list(revIDs(a.RemovedRevs)))
	}
	if len(a.EditedRevisions) > 0 {
		p("**Изменены существующие ревизии** (схема у Python той же головы может отличаться): %s.\n\n",
			list(a.EditedRevisions))
	}

	p("## Промпты\n\n")
	p("Сравнивается текст строк, из которых `tools/prompts/extract.py` извлёк промпт на пине `%s` "+
		"(`prompts/manifest.lock.json`). Окончательный ответ — `extract.py --check` в venv новой версии "+
		"(`docs/catchup.md`, шаг 3).\n\n", a.PromptPin)
	if len(a.Prompts) == 0 {
		p("Текст пина не изменился ни у одного промпта со строковым источником.\n\n")
	} else {
		p("| Промпт | Файл | Текст пина в from | Текст пина в to |\n|---|---|---|---|\n")
		for _, c := range a.Prompts {
			p("| `%s` | `%s` | %s | %s |\n", c.ID, rel(c.File), yesNo(c.AtFrom), yesNo(c.AtTo))
		}
		p("\n")
	}
	if len(a.PromptDrift) > 0 {
		p("Расходятся с пином на обеих точках: %s.\n\n", list(promptIDs(a.PromptDrift)))
	}
	if len(a.PromptFuncs) > 0 {
		p("Источник — функция в изменённом файле (проверить `extract.py --check`): %d промптов, %s.\n\n",
			len(a.PromptFuncs), list(a.PromptFuncs))
	}
	if len(a.PromptModules) > 0 {
		p("Изменённые модули промптов (`check_modules` и источники-функции; новый текст промпта вне lock "+
			"виден только `extract.py --check`/`--survey`, флаг `prompt-module`): %s.\n\n",
			list(relAll(m, a.PromptModules)))
	}

	p("## openapi.json\n\n")
	if a.OpenAPI == nil {
		p("Без изменений.\n\n")
	} else {
		p("Схемы: добавлены %s; удалены %s; изменены %s.\n\n", list(a.OpenAPI.AddedSchemas),
			list(a.OpenAPI.RemovedSchemas), list(a.OpenAPI.ChangedSchemas))
		if len(a.OpenAPI.Ops) > 0 {
			p("| Операция | Изменение | Схемы | docs/routes.tsv | Предложение |\n|---|---|---|---|---|\n")
			for _, o := range a.OpenAPI.Ops {
				st := o.RouteStatus
				if st == "" {
					st = "нет в таблице"
				}
				p("| `%s` | %s | %s | %s | %s |\n", o.Op, o.Change, list(o.Schemas), st, proposalRU[o.Proposal])
			}
			p("\n")
		}
	}

	p("## config.py\n\n")
	if a.Config.Empty() {
		p("Ключи и умолчания без изменений.\n\n")
	} else {
		p("- новые env: %s\n- удалённые env: %s\n- переименованные env: %s\n- новые умолчания: %s\n"+
			"- удалённые умолчания: %s\n", list(a.Config.AddedEnv), list(a.Config.RemovedEnv),
			list(a.Config.RenamedEnv), list(a.Config.AddedDefault), list(a.Config.RemovedDefault))
		for _, c := range a.Config.ChangedDefault {
			p("- `%s`: `%s` → `%s`\n", c.Name, cell(c.From), cell(c.To))
		}
		p("\n")
	}

	p("## Плагин Hermes\n\n")
	if len(a.Hermes) == 0 {
		p("Без изменений.\n\n")
	} else {
		p("На familyclaw стоит плагин 1.2.4; изменения важны, только если плагин обновится (D-R9).\n\n")
		for _, f := range a.Hermes {
			p("- %s `%s` +%d/−%d\n", f.Status, f.Path, f.Added, f.Deleted)
		}
		p("\n")
	}

	p("## Коммиты\n\n")
	p("| Коммит | Дата | Тема | Области | Прод-путь | Флаги | Предложение |\n|---|---|---|---|---|---|---|\n")
	for _, c := range a.Commits {
		p("| `%s` | %s | %s | %s | %s | %s | %s |\n", short(c.SHA), c.Date, cell(c.Subject), list(c.Areas),
			yesNo(c.Prod), cell(list(c.Flags)), proposalRU[c.Proposal])
	}
	p("\n")

	p("## Файлы\n\n")
	p("| Файл | Статус | +/− | Область | Go | Прод-путь | Предложение | Почему |\n|---|---|---|---|---|---|---|---|\n")
	for _, f := range a.Files {
		p("| `%s` | %s | +%d/−%d | %s | %s | %s | %s | %s |\n", rel(f.Path), f.Status, f.Added, f.Deleted, f.Area,
			list(f.Go), yesNo(f.Prod), proposalRU[f.Proposal], cell(f.Why))
	}
	return b.String()
}

func (a *Analysis) serverFiles(m *AreaMap) []FileChange {
	var out []FileChange
	for _, f := range a.Files {
		if _, ok := m.Rel(f.Path); ok {
			out = append(out, f)
		}
	}
	return out
}

func (a *Analysis) openAPIOps() int {
	if a.OpenAPI == nil {
		return 0
	}
	return len(a.OpenAPI.Ops)
}

func revIDs(rs []Revision) []string {
	var out []string
	for _, r := range rs {
		out = append(out, r.ID)
	}
	return out
}

func promptIDs(cs []PromptChange) []string {
	var out []string
	for _, c := range cs {
		out = append(out, c.ID)
	}
	return out
}

func relAll(m *AreaMap, ps []string) []string {
	var out []string
	for _, p := range ps {
		r, _ := m.Rel(p)
		out = append(out, r)
	}
	return out
}

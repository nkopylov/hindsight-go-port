package tools

import (
	"context"
	"errors"
	"fmt"

	"github.com/nkopylov/hindsight-go-port/internal/mcp/catalog"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/server"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func init() {
	register("list_banks", listBanksTool)
	register("create_bank", createBankTool)
	register("get_bank", getBankTool)
	register("get_bank_stats", getBankStatsTool)
	register("update_bank", updateBankTool)
	register("delete_bank", deleteBankTool)
	register("clear_memories", clearMemoriesTool)
	register("list_tags", listTagsTool)
}

// dumpsResult is a bank tool's own json.dumps(value, indent=2[, default=str]) with its error
// payload {"error": str(e), **extra}.
func (x *call) dumpsResult(v any, err error, defaultStr bool, rejected, failed string, extra ...any) (*server.Result, error) {
	if err == nil {
		var text string
		if text, err = pyjson.Dumps(v, pyjson.Options{EnsureASCII: true, Indent: pyjson.Spaces(2), DefaultStr: defaultStr}); err == nil {
			return x.text(text)
		}
	}
	var ve *ValidationError
	if errors.As(err, &ve) {
		x.log().Warn(fmt.Sprintf("%s: %s", rejected, err))
	} else {
		x.log().Error(fmt.Sprintf("%s: %s", failed, err))
	}
	return x.fail(err.Error(), extra...)
}

func listBanksTool(ctx context.Context, x *call, a *catalog.ListBanksArgs) (*server.Result, error) {
	data, err := x.Engine.ListBanks(ctx, x.rc(), a.Query, a.Limit, a.Offset)
	return x.dumpsResult(data, err, false, "Operation rejected", "Error listing banks", "banks", []any{})
}

func createBankTool(ctx context.Context, x *call, a *catalog.CreateBankArgs) (*server.Result, error) {
	var profile *pyjson.OrderedMap
	var err error
	if a.Name != nil || a.Mission != nil {
		profile, err = x.Engine.UpdateBank(ctx, x.rc(), a.BankID, &BankUpdate{Create: true, Name: a.Name, Mission: a.Mission})
	} else {
		profile, err = x.Engine.EnsureBankProfile(ctx, x.rc(), a.BankID)
	}
	return x.dumpsResult(profile, err, false, "Operation rejected", "Error creating bank")
}

func getBankStatsTool(ctx context.Context, x *call, a *catalog.GetBankStatsArgs) (*server.Result, error) {
	bank, ok, err := x.resolveBank(ctx, a.BankID)
	if err == nil && !ok {
		return x.fail("No bank_id configured")
	}
	var stats any
	if err == nil {
		stats, err = x.Engine.GetBankStats(ctx, x.rc(), bank)
	}
	return x.dumpsResult(stats, err, true, "Operation rejected", "Error getting bank stats")
}

func getBankTool(ctx context.Context, x *call, a *catalog.GetBankArgs) (*server.Result, error) {
	return x.run(ctx, spec{bankID: a.BankID, action: "getting bank"}, func(bank string) (any, error) {
		p, err := x.Engine.GetBankProfile(ctx, x.rc(), bank)
		if err != nil {
			return nil, err
		}
		if p == nil {
			return nil, notFound("Bank '%s' not found", bank)
		}
		return p, nil
	})
}

func updateBankTool(ctx context.Context, x *call, a *catalog.UpdateBankArgs) (*server.Result, error) {
	return x.run(ctx, spec{bankID: a.BankID, action: "updating bank", policy: rejection}, func(bank string) (any, error) {
		effective := pyjson.NewOrderedMap()
		merge(effective, a.ConfigUpdates)
		if _, set := effective.Get("reflect_mission"); a.Mission != nil && !set {
			effective.Set("reflect_mission", *a.Mission)
		}
		u := &BankUpdate{Name: a.Name}
		if effective.Len() > 0 {
			u.ConfigUpdates = effective
		}
		return x.Engine.UpdateBank(ctx, x.rc(), bank, u)
	})
}

func deleteBankTool(ctx context.Context, x *call, a *catalog.DeleteBankArgs) (*server.Result, error) {
	return x.run(ctx, spec{bankID: a.BankID, compact: true, action: "deleting bank"}, func(bank string) (any, error) {
		res, err := x.Engine.DeleteBank(ctx, x.rc(), bank, nil, true)
		if err != nil {
			return nil, err
		}
		return merge(om("status", "deleted", "bank_id", bank), res), nil
	})
}

func clearMemoriesTool(ctx context.Context, x *call, a *catalog.ClearMemoriesArgs) (*server.Result, error) {
	return x.run(ctx, spec{bankID: a.BankID, compact: true, action: "clearing memories"}, func(bank string) (any, error) {
		res, err := x.Engine.DeleteBank(ctx, x.rc(), bank, a.Type, false)
		if err != nil {
			return nil, err
		}
		return merge(om("status", "cleared", "bank_id", bank), res), nil
	})
}

func listTagsTool(ctx context.Context, x *call, a *catalog.ListTagsArgs) (*server.Result, error) {
	return x.run(ctx, spec{bankID: a.BankID, action: "listing tags"}, func(bank string) (any, error) {
		return x.Engine.ListTags(ctx, x.rc(), bank, a.Q, a.Limit, a.Offset)
	})
}

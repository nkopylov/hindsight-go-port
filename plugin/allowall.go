package plugin

import "context"

// AllowAll is an OperationValidator that refuses and changes nothing, to embed in one's own.
type AllowAll struct{}

func (AllowAll) allowAll() {}

// Precheck is in OperationValidator.
func (AllowAll) Precheck(context.Context, *PrecheckRequest) error { return nil }

// ValidateRetain is in OperationValidator.
func (AllowAll) ValidateRetain(context.Context, *RetainRequest) error { return nil }

// ValidateRecall is in OperationValidator.
func (AllowAll) ValidateRecall(context.Context, *RecallRequest) error { return nil }

// ValidateReflect is in OperationValidator.
func (AllowAll) ValidateReflect(context.Context, *ReflectRequest) error { return nil }

// OnRetainComplete is in OperationValidator.
func (AllowAll) OnRetainComplete(context.Context, *RetainResult) error { return nil }

// OnRecallComplete is in OperationValidator.
func (AllowAll) OnRecallComplete(context.Context, *RecallResult) error { return nil }

// OnReflectComplete is in OperationValidator.
func (AllowAll) OnReflectComplete(context.Context, *ReflectResult) error { return nil }

// FilterRetainFacts is in OperationValidator.
func (AllowAll) FilterRetainFacts(context.Context, *RetainFacts) ([]Review, error) { return nil, nil }

// FilterConsolidationActions is in OperationValidator.
func (AllowAll) FilterConsolidationActions(context.Context, *ConsolidationActions) ([]Review, error) {
	return nil, nil
}

// ReadScope is in OperationValidator.
func (AllowAll) ReadScope(context.Context, Actor, string) ([]TagGroup, error) { return nil, nil }

// WriteScope is in OperationValidator.
func (AllowAll) WriteScope(context.Context, Actor, string) ([]string, error) { return nil, nil }

// ValidateBankRead is in OperationValidator.
func (AllowAll) ValidateBankRead(context.Context, *BankReadRequest) error { return nil }

// ValidateBankWrite is in OperationValidator.
func (AllowAll) ValidateBankWrite(context.Context, *BankWriteRequest) error { return nil }

// ValidateCreateBank is in OperationValidator.
func (AllowAll) ValidateCreateBank(context.Context, Actor, string) error { return nil }

// ValidateImport is in OperationValidator.
func (AllowAll) ValidateImport(context.Context, *ImportRequest) error { return nil }

// FilterBankList is in OperationValidator.
func (AllowAll) FilterBankList(_ context.Context, _ Actor, banks []string) ([]string, error) {
	return banks, nil
}

// ValidateMentalModelGet is in OperationValidator.
func (AllowAll) ValidateMentalModelGet(context.Context, Actor, string, string) error { return nil }

// ValidateMentalModelRefresh is in OperationValidator.
func (AllowAll) ValidateMentalModelRefresh(context.Context, Actor, string, string) error { return nil }

// ValidateMentalModelCandidate is in OperationValidator.
func (AllowAll) ValidateMentalModelCandidate(context.Context, *MentalModelCandidate) error {
	return nil
}

// OnMentalModelGetComplete is in OperationValidator.
func (AllowAll) OnMentalModelGetComplete(context.Context, *MentalModelRead) error { return nil }

// OnMentalModelRefreshComplete is in OperationValidator.
func (AllowAll) OnMentalModelRefreshComplete(context.Context, *MentalModelRefresh) error { return nil }

// ValidateMemoryUpdate is in OperationValidator.
func (AllowAll) ValidateMemoryUpdate(context.Context, *MemoryUpdateRequest) error { return nil }

// OnMemoryUpdateComplete is in OperationValidator.
func (AllowAll) OnMemoryUpdateComplete(context.Context, *MemoryUpdateResult) error { return nil }

// OnFileConvertComplete is in OperationValidator.
func (AllowAll) OnFileConvertComplete(context.Context, *FileConvertResult) error { return nil }

// OnSessionTurnsAppended is in OperationValidator.
func (AllowAll) OnSessionTurnsAppended(context.Context, *SessionTurns) error { return nil }

// OnSessionSearchComplete is in OperationValidator.
func (AllowAll) OnSessionSearchComplete(context.Context, *SessionSearch) error { return nil }

// ValidateKnowledgeBankRead is in OperationValidator.
func (AllowAll) ValidateKnowledgeBankRead(context.Context, *KnowledgeBankReadRequest) error {
	return nil
}

// ValidateKnowledgeBankWrite is in OperationValidator.
func (AllowAll) ValidateKnowledgeBankWrite(context.Context, *KnowledgeBankWriteRequest) error {
	return nil
}

// ValidateCreateKnowledgeBank is in OperationValidator.
func (AllowAll) ValidateCreateKnowledgeBank(context.Context, Actor, string) error { return nil }

// FilterKnowledgeBankList is in OperationValidator.
func (AllowAll) FilterKnowledgeBankList(_ context.Context, _ Actor, banks []string) ([]string, error) {
	return banks, nil
}

// OnKnowledgeBankSearchComplete is in OperationValidator.
func (AllowAll) OnKnowledgeBankSearchComplete(context.Context, *KnowledgeBankSearch) error {
	return nil
}

// OnKnowledgeBankIngestComplete is in OperationValidator.
func (AllowAll) OnKnowledgeBankIngestComplete(context.Context, *KnowledgeBankIngest) error {
	return nil
}

// OnKnowledgeBankDeleteComplete is in OperationValidator.
func (AllowAll) OnKnowledgeBankDeleteComplete(context.Context, *KnowledgeBankDelete) error {
	return nil
}

// FilterMCPTools is in OperationValidator.
func (AllowAll) FilterMCPTools(_ context.Context, _ Actor, _ string, tools []string) ([]string, error) {
	return tools, nil
}

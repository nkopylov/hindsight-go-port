// Package queue is the claim side of async_operations: the claim queries for the shared and the
// reserved pools, the serialization predicates, fold peers, and the worker's terminal writes.
package queue

import (
	"fmt"
	"slices"
	"strings"
)

// KeySerializationSQL keeps one serialization_key to a single in-flight run, claimed oldest first;
// alias is the candidate row's alias in table.
func KeySerializationSQL(table, alias string) string {
	return `
        (` + alias + `.serialization_key IS NULL OR NOT EXISTS (
            SELECT 1 FROM ` + table + ` doc_peer
            WHERE doc_peer.bank_id = ` + alias + `.bank_id
              AND doc_peer.serialization_key = ` + alias + `.serialization_key
              AND doc_peer.operation_type = ` + alias + `.operation_type
              AND (
                  doc_peer.status = 'processing'
                  OR (doc_peer.status = 'pending'
                      AND doc_peer.task_payload IS NOT NULL
                      AND (doc_peer.next_retry_at IS NULL OR doc_peer.next_retry_at <= NOW())
                      AND (doc_peer.created_at < ` + alias + `.created_at
                           OR (doc_peer.created_at = ` + alias + `.created_at
                               AND doc_peer.operation_id < ` + alias + `.operation_id)))
              )
        ))
    `
}

var bankSerializedTypes = []string{"graph_maintenance", "consolidation"}

// BankSerializationSQL keeps one bank to a single in-flight run of the bank-serialized types.
// opType "" is the mixed-type form, where rows of other types fall through; otherwise opType must
// be one of those types.
func BankSerializationSQL(table, alias, opType string) string {
	var guard, peerType string
	switch {
	case opType == "":
		quoted := make([]string, len(bankSerializedTypes))
		for i, t := range bankSerializedTypes {
			quoted[i] = "'" + t + "'"
		}
		guard = alias + ".operation_type NOT IN (" + strings.Join(quoted, ", ") + ") OR "
		peerType = alias + ".operation_type"
	case slices.Contains(bankSerializedTypes, opType):
		peerType = "'" + opType + "'"
	default:
		panic(fmt.Sprintf("%s is not serialised per bank: %v", opType, bankSerializedTypes))
	}
	return `
        (` + guard + `NOT EXISTS (
            SELECT 1 FROM ` + table + ` bank_peer
            WHERE bank_peer.bank_id = ` + alias + `.bank_id
              AND bank_peer.operation_type = ` + peerType + `
              AND (
                  bank_peer.status = 'processing'
                  OR (bank_peer.status = 'pending'
                      AND bank_peer.task_payload IS NOT NULL
                      AND (bank_peer.next_retry_at IS NULL OR bank_peer.next_retry_at <= NOW())
                      AND (bank_peer.created_at < ` + alias + `.created_at
                           OR (bank_peer.created_at = ` + alias + `.created_at
                               AND bank_peer.operation_id < ` + alias + `.operation_id)))
              )
        ))
    `
}

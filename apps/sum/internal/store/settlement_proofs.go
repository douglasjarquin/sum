package store

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
)

// SettlementProofRefRow carries the exact journaled settlement identity needed
// to recompute proof ownership before any custody cleanup uses a stored ref.
type SettlementProofRefRow struct {
	ConnectionID           string
	AccountEpoch           string
	QuestionID             string
	ProviderRequestID      string
	ProviderRequestVersion int64
	SettlementRemoteKey    string
	SettlementReceiptRef   string
}

// SettlementProofRefParts is the canonical opaque custody reference derivation
// for one remotely confirmed settlement. It commits to the exact connection,
// epoch, question, provider request, and remote settlement key without containing
// or revealing the provider continuation token itself.
func SettlementProofRefParts(connectionID, accountEpoch, questionID, providerRequestID string, providerRequestVersion int64, settlementRemoteKey string) string {
	sum := sha256.Sum256([]byte("settlement-proof\x00" + connectionID + "\x00" + accountEpoch + "\x00" + questionID + "\x00" + providerRequestID + "\x00" + fmt.Sprint(providerRequestVersion) + "\x00" + settlementRemoteKey))
	return "settlement-proof/" + hex.EncodeToString(sum[:])
}

func SettlementProofRef(question ProviderQuestion) string {
	return SettlementProofRefParts(question.ConnectionID, question.AccountEpoch, question.QuestionID, question.ProviderRequestID, question.ProviderRequestVersion, question.SettlementRemoteKey)
}

func (row SettlementProofRefRow) DerivedRef() string {
	return SettlementProofRefParts(row.ConnectionID, row.AccountEpoch, row.QuestionID, row.ProviderRequestID, row.ProviderRequestVersion, row.SettlementRemoteKey)
}

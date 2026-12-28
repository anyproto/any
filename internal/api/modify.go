package api

// ModifyResult is the response shape for Space.Modify, Space.Delete,
// and PropertiesAPI.Set. RecordIds mirrors the input order — clients
// use RecordIds[0] to read auto-derived ids when they submitted a
// record with empty Id. ChangeId is empty on local-scope writes, and
// both VersionId and ChangeId are empty when every record of a synced
// write was refused because it does not exist on this device (nothing
// is written).
//
// Rejections lists the ops or records a handler refused (kind
// mismatch, unknown property, immutable field, tombstoned or absent
// record…). A record refused because it does not exist here is left
// out of the change; other rejections come from a change that still
// committed with this versionId/changeId while those ops did not
// land. Empty / omitted means everything took.
type ModifyResult struct {
	VersionId  string        `json:"versionId"`
	ChangeId   string        `json:"changeId"`
	RecordIds  []string      `json:"recordIds"`
	Rejections []OpRejection `json:"rejections,omitempty"`
}

// OpRejection mirrors space.OpRejection 1:1 on the wire. RecordIndex
// and OpIndex are positional; RecordId resolves the auto-derived id
// for empty-id records; Reason is human-readable text from the
// handler. OpIndex == -1 means the whole record was rejected
// (BeforeCreate / BeforeDelete).
type OpRejection struct {
	RecordIndex int    `json:"recordIndex"`
	RecordId    string `json:"recordId,omitempty"`
	OpIndex     int    `json:"opIndex"`
	Reason      string `json:"reason"`
}

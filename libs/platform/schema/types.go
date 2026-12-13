// Package schema 承载公共合同共用的不可变引用类型。
package schema

import "nice-wiki/libs/platform"

type (
	Identifier = platform.Identifier
	Hash       = platform.Hash
	Timestamp  = platform.Timestamp
	Revision   = int
)

type PublishedRevisionRef struct {
	ContentHash         Hash       `json:"contentHash"`
	DataEpoch           Identifier `json:"dataEpoch"`
	DocumentId          Identifier `json:"documentId"`
	PublishedRevisionId Identifier `json:"publishedRevisionId"`
	Revision            Revision   `json:"revision"`
	SchemaVersion       int        `json:"schemaVersion"`
}

type MemoryContext struct {
	TaskID          string   `json:"taskId"`
	Language        string   `json:"language"`
	Text            string   `json:"text"`
	VersionHash     Hash     `json:"versionHash"`
	MappingRevision Revision `json:"mappingRevision"`
	ByteSize        int64    `json:"byteSize"`
}

type ObjectRef struct {
	ByteSize  int        `json:"byteSize"`
	MediaType string     `json:"mediaType"`
	ObjectId  Identifier `json:"objectId"`
	Owner     string     `json:"owner"`
	Sha256    Hash       `json:"sha256"`
	Version   Revision   `json:"version"`
}

type AssetVersionRef struct {
	AssetId   Identifier `json:"assetId"`
	ByteSize  int        `json:"byteSize"`
	MediaType string     `json:"mediaType"`
	Sha256    Hash       `json:"sha256"`
	Version   Revision   `json:"version"`
}

type EmbeddingSpace struct {
	Dimensions           int    `json:"dimensions"`
	ModelVersion         string `json:"modelVersion"`
	PreprocessingVersion string `json:"preprocessingVersion"`
	Provider             string `json:"provider"`
	SpaceId              Hash   `json:"spaceId"`
}

type PageInfo struct {
	HasMore    bool    `json:"hasMore"`
	NextCursor *string `json:"nextCursor,omitempty"`
}

type AcceptedJob struct {
	JobId       Identifier `json:"jobId"`
	OperationId Identifier `json:"operationId"`
	State       any        `json:"state"`
}

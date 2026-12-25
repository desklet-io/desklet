package hostapi

const (
	MaxStateBody        = 26740516
	MaxSyncWait         = 45
	MaxSyncCommands     = 50
	MaxAckBody          = 86400
	MaxAcks             = 100
	MaxRunStateBody     = 64 << 10
	MaxEventsBody       = 1 << 20
	MaxEvents           = 200
	MaxRequestBody      = 32 << 10
	MaxChangesBody      = 2 << 20
	MaxChangedFiles     = 5000
	MaxPatchBody        = 8 << 20
	MaxCopyBody         = 135168
	MaxStepBody         = 128 << 10
	MaxSourceDeleteBody = 4 << 10
	MaxPRBody           = 128 << 10
	MaxMergeBody        = 256 << 10
	MaxMergeFiles       = 50
	MaxMergeFile        = 1 << 20
	MaxMergeResult      = 2 << 20
)

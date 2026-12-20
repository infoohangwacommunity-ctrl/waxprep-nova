package hardcoding

// Symbol names the detector matches on are declared as named constants, not
// inline literals. This is the pattern the detector itself requires of other
// code: technical states are declared constants, so they are reviewable and
// never read as natural-language vocabulary.

// Matcher and transformer method names on strings and bytes.
const (
	symContains     = "Contains"
	symContainsAny  = "ContainsAny"
	symContainsFunc = "ContainsFunc"
	symContainsRune = "ContainsRune"
	symCompare      = "Compare"
	symCount        = "Count"
	symEqualFold    = "EqualFold"
	symHasPrefix    = "HasPrefix"
	symHasSuffix    = "HasSuffix"
	symIndex        = "Index"
	symIndexAny     = "IndexAny"
	symIndexFunc    = "IndexFunc"
	symIndexRune    = "IndexRune"
)

// Regular expression method and function names.
const (
	symMatch       = "Match"
	symMatchString = "MatchString"
	symCompile     = "Compile"
	symMustCompile = "MustCompile"
)

// Sorted-table and slice search names.
const (
	symSearchFloat64s = "SearchFloat64s"
	symSearchInts     = "SearchInts"
	symSearchStrings  = "SearchStrings"
	symSlicesIndex    = "Index"
	symSlicesContains = "Contains"
)

// Provenance and environment access names.
const (
	symReveal    = "Reveal"
	symGetenv    = "Getenv"
	symLookupEnv = "LookupEnv"
)

// Decoder method names.
const (
	symDecodeString = "DecodeString"
)

// Builtins.
const (
	symAppend = "append"
	symLen    = "len"
)

// Identifier literal names.
const (
	identTrue  = "true"
	identFalse = "false"
)

// Environment variable tokens, declared as a distinct type so a token check
// can never be confused with natural-language comparison.
type envToken string

const (
	tokenTest   envToken = "TEST"
	tokenCI     envToken = "CI"
	tokenGoTest envToken = "GOTEST"
)

// Directory names excluded from package discovery.
const (
	dirTestdata    = "testdata"
	dirVendor      = "vendor"
	dirNodeModules = "node_modules"
)

// Type and package tokens compared by the analyzers.
const (
	typeStringName = "string"
	pkgUnsafe      = "unsafe"
)

// Stateful accumulator methods, comparison oracles and error dispatch added
// after the Stage 02 red-team review.
const (
	symString            = "String"
	symBytes             = "Bytes"
	symWriteString       = "WriteString"
	symWrite             = "Write"
	symWriteByte         = "WriteByte"
	symWriteRune         = "WriteRune"
	symDeepEqual         = "DeepEqual"
	symEqual             = "Equal"
	symIs                = "Is"
	symFindString        = "FindString"
	symFind              = "Find"
	symFindIndex         = "FindIndex"
	symFindStringIndex   = "FindStringIndex"
	symFindSubmatch      = "FindStringSubmatch"
	symFindSubmatchIndex = "FindStringSubmatchIndex"
	nameBuilder          = "Builder"
	nameBuffer           = "Buffer"
	nameEncoder          = "Encoder"
	nameDecoder          = "Decoder"
)

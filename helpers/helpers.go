package helpers

import (
	"bytes"
	crand "crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/pkg/dbhold"
	"github.com/gin-gonic/gin"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/transform"
)

type ErrorResponse struct {
	StatusCode int
	Title      string
	Message    string
	// Code is an optional machine-readable error code, sent as
	// errors[0].code when set.
	Code string
}

func (e ErrorResponse) Error() string {
	return e.Message
}

// Helper functions
func NewBadRequestError(message string) ErrorResponse {
	return ErrorResponse{
		StatusCode: http.StatusBadRequest,
		Title:      "Bad Request",
		Message:    message,
	}
}

func NewInternalServerError(message string) ErrorResponse {
	return ErrorResponse{
		StatusCode: http.StatusInternalServerError,
		Title:      "Internal Server Error",
		Message:    message,
	}
}

func NewNotFoundError(message string) ErrorResponse {
	return ErrorResponse{
		StatusCode: http.StatusNotFound,
		Title:      "Not Found",
		Message:    message,
	}
}

func NewForbiddenError(message string) ErrorResponse {
	return ErrorResponse{
		StatusCode: http.StatusForbidden,
		Title:      "Forbidden",
		Message:    message,
	}
}

func NewUnauthorizedError(message string) ErrorResponse {
	return ErrorResponse{
		StatusCode: http.StatusUnauthorized,
		Title:      "Unauthorized",
		Message:    message,
	}
}

func NewPaymentRequiredError(message string) ErrorResponse {
	return ErrorResponse{
		StatusCode: http.StatusPaymentRequired,
		Title:      "Payment Required",
		Message:    message,
	}
}

func NewConflictError(message string) ErrorResponse {
	return ErrorResponse{
		StatusCode: http.StatusConflict,
		Title:      "Conflict",
		Message:    message,
	}
}

// NewUnprocessableEntityError is a 422 with a machine-readable code (empty
// for none).
func NewUnprocessableEntityError(message, code string) ErrorResponse {
	return ErrorResponse{
		StatusCode: http.StatusUnprocessableEntity,
		Title:      "Unprocessable Entity",
		Message:    message,
		Code:       code,
	}
}

func KeyValueOrZero(dat map[string]any, key string) int {
	if val, ok := dat[key]; ok {
		val, ok := val.(int)
		if ok {
			return val
		}
	}
	return 0
}

func KeyValueInt32OrZero(dat map[string]any, key string) int {
	if val, ok := dat[key]; ok {
		val, ok := val.(int32)
		if ok {
			return int(val)
		}
	}
	return 0
}

func CopyRequestBody(r *http.Request) ([]byte, error) {
	// Check if the body is nil
	if r.Body == nil {
		return nil, nil
	}

	// Read the body
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}

	// Restore the io.ReadCloser to its original state
	r.Body = io.NopCloser(bytes.NewBuffer(body))

	// Return the copied body
	return body, nil
}

func EstimateTokenCount(text string) int {
	// Constants for estimation
	const (
		averageWordLength = 4.7
		tokensPerWord     = 1.3
	)

	// Split the text into words
	words := strings.FieldsFunc(text, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	})

	// Count the number of words
	wordCount := len(words)

	// Estimate the number of tokens
	estimatedTokens := int(float64(wordCount) * tokensPerWord)

	// Add an estimate for punctuation and special characters
	nonAlphanumericCount := 0
	for _, char := range text {
		if !unicode.IsLetter(char) && !unicode.IsNumber(char) && !unicode.IsSpace(char) {
			nonAlphanumericCount++
		}
	}

	estimatedTokens += nonAlphanumericCount

	return estimatedTokens
}

func DecodeToUTF8(s string) (string, error) {
	// Step 1: Decode base64
	decodedBytes, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return "", fmt.Errorf("base64 decoding failed: %v", err)
	}

	// Step 2: Payloads written by the UI (and by anything base64-encoding UTF-8
	// bytes) are already UTF-8 — re-decoding them as Windows-1252 turns every
	// non-ASCII character into mojibake, so hand them back untouched.
	if utf8.Valid(decodedBytes) {
		return string(decodedBytes), nil
	}

	// Step 3: Not valid UTF-8. Historically the import wizard used btoa(), which
	// writes U+0080-U+00FF as single bytes, so fall back to Windows-1252.
	reader := transform.NewReader(strings.NewReader(string(decodedBytes)), charmap.Windows1252.NewDecoder())
	utf8Bytes, err := io.ReadAll(reader)
	if err != nil {
		return "", fmt.Errorf("conversion to UTF-8 failed: %v", err)
	}

	return string(utf8Bytes), nil
}

// GenerateRandomString returns a random alphanumeric string of the given
// length, drawn from crypto/rand. It is used for security tokens (the SSO
// nonce), so it must stay unpredictable.
func GenerateRandomString(length int) string {
	const letterBytes = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	// Reject bytes at or above the largest multiple of len(letterBytes) that
	// fits in a byte, so every letter is equally likely.
	const limit = 256 - 256%len(letterBytes)

	b := make([]byte, 0, length)
	buf := make([]byte, length+length/4+1)
	for len(b) < length {
		// crypto/rand.Read never returns an error (Go 1.24+); it crashes the
		// program instead if the system source fails.
		_, _ = crand.Read(buf)
		for _, v := range buf {
			if int(v) >= limit {
				continue
			}
			b = append(b, letterBytes[int(v)%len(letterBytes)])
			if len(b) == length {
				break
			}
		}
	}

	return string(b)
}

func IntToObjectId(id uint) *string {
	strID := fmt.Sprintf("%d", id)
	return &strID
}

// SendErrorResponse sends a standardized error response to the client
// It handles different error types, particularly ErrorResponse
// DatabaseUnavailableRetryAfter is the Retry-After, in seconds, of a 503
// database_unavailable.
const DatabaseUnavailableRetryAfter = "5"

// SendDatabaseUnavailable answers 503 with Retry-After and the code
// database_unavailable: the database could not be used (a failover), so the
// request may be made again shortly. Nothing was written.
func SendDatabaseUnavailable(c *gin.Context) {
	c.Header("Retry-After", DatabaseUnavailableRetryAfter)
	SendErrorResponse(c, databaseUnavailable)
}

var databaseUnavailable = ErrorResponse{
	StatusCode: http.StatusServiceUnavailable,
	Title:      "Service Unavailable",
	Message:    "The database is not available (a failover may be in progress); try again shortly",
	Code:       "database_unavailable",
}

// DatabaseUnavailableBody is the JSON body SendDatabaseUnavailable sends.
func DatabaseUnavailableBody() []byte {
	body, _ := json.Marshal(gin.H{"errors": []gin.H{{
		"title":  databaseUnavailable.Title,
		"detail": databaseUnavailable.Message,
		"code":   databaseUnavailable.Code,
	}}})
	return body
}

func SendErrorResponse(c *gin.Context, err error) {
	switch e := err.(type) {
	case ErrorResponse:
		body := gin.H{
			"title":  e.Title,
			"detail": e.Message,
		}
		if e.Code != "" {
			body["code"] = e.Code
		}
		c.JSON(e.StatusCode, gin.H{
			"errors": []gin.H{body},
		})
	default:
		// A wrapped error that converts itself into a coded ErrorResponse
		// (a licence limit refusal: 409 QUOTA_EXCEEDED) keeps its status.
		var he ErrorResponse
		if errors.As(err, &he) && he.Code != "" {
			SendErrorResponse(c, he)
			return
		}
		if dbhold.IsUnavailable(err) {
			SendDatabaseUnavailable(c)
			return
		}
		// Unexpected error type
		c.JSON(http.StatusInternalServerError, gin.H{
			"errors": []gin.H{{
				"title":  "Internal Server Error",
				"detail": err.Error(),
			}},
		})
	}
}

// JSONMapAccessor provides convenient access to values in a JSONMap
type JSONMapAccessor struct {
	data map[string]interface{}
}

// NewJSONMapAccessor creates a new JSONMapAccessor
func NewJSONMapAccessor(data map[string]interface{}) *JSONMapAccessor {
	return &JSONMapAccessor{data: data}
}

// GetString retrieves a string value from the JSONMap
func (a *JSONMapAccessor) GetString(key, defaultValue string) string {
	if v, ok := a.data[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}

		return ""
	}

	return defaultValue
}

// GetSlice retrieves a []interface{} value from the JSONMap
func (a *JSONMapAccessor) GetSlice(key string) []interface{} {
	if v, ok := a.data[key]; ok {
		if slice, ok := v.([]interface{}); ok {
			return slice
		}
	}

	return nil
}

func ValidateEmailDomain(email string) error {
	appConfig := config.Get("")

	if len(appConfig.FilterSignupDomains) == 0 {
		return nil
	}

	parts := strings.Split(email, "@")
	if len(parts) != 2 {
		return fmt.Errorf("invalid email address")
	}

	domain := strings.ToLower(parts[1])
	for _, allowed := range appConfig.FilterSignupDomains {
		if strings.ToLower(allowed) == domain {
			return nil
		}
	}

	return fmt.Errorf("email domain '%s' is not permitted", domain)
}

func HashString(s string) string {
	hasher := sha256.New()
	hasher.Write([]byte(s))
	return hex.EncodeToString(hasher.Sum(nil))
}

// CalculatePKCEChallengeS256 calculates the S256 PKCE code challenge.
// It takes the code verifier, computes its SHA256 hash, and then Base64 URL encodes the hash.
func CalculatePKCEChallengeS256(codeVerifier string) string {
	// Calculate SHA256 hash
	sha256Hash := sha256.Sum256([]byte(codeVerifier))

	// Base64 URL encode the hash
	// The standard base64.URLEncoding uses padding, which should be removed for PKCE.
	challenge := base64.URLEncoding.WithPadding(base64.NoPadding).EncodeToString(sha256Hash[:])
	return challenge
}

// ValidPKCEValue reports whether v has the syntax RFC 7636 (section 4.1
// and 4.2) requires of a code_verifier or code_challenge: 43 to 128
// characters of [A-Za-z0-9-._~]. An S256 challenge is always 43.
func ValidPKCEValue(v string) bool {
	if len(v) < 43 || len(v) > 128 {
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9',
			c == '-', c == '.', c == '_', c == '~':
		default:
			return false
		}
	}
	return true
}

func DaysLeft(targetDate time.Time) int {
	now := time.Now().UTC().Truncate(24 * time.Hour)
	normalizedTarget := targetDate.UTC().Truncate(24 * time.Hour)

	return int(normalizedTarget.Sub(now).Hours() / 24)
}

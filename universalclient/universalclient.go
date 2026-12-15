package universalclient

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/tracing"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
	yaml "github.com/pb33f/go-yaml"
	"github.com/pb33f/libopenapi"
	"github.com/pb33f/libopenapi/datamodel"
	"github.com/pb33f/libopenapi/datamodel/high/base"
	v3 "github.com/pb33f/libopenapi/datamodel/high/v3"
)

type ResponseFormat int

const (
	ResponseFormatDefault ResponseFormat = iota
	ResponseFormatJSON
	ResponseFormatXML
)

type AuthMethod int

const (
	AuthNone AuthMethod = iota
	AuthBearer
	AuthBasic
	AuthApiKey
	AuthOAuth2
	// Add more auth methods as needed
)

type AuthSchemeInfo struct {
	Name        string
	Type        string
	Description string
	In          string // For APIKey auth, specifies whether it's in header or query
	KeyName     string // For APIKey auth, specifies the name of the key
}

type AuthConfig struct {
	Schemes []AuthScheme
}

type AuthScheme struct {
	Method     AuthMethod
	Name       string // The name of the scheme in the OpenAPI spec
	Token      string
	Username   string
	Password   string
	ApiKeyName string
	ApiKeyIn   string // 'header' or 'query'
}

// OperationInputs represents the expected inputs for an operation
type OperationInputs struct {
	PathParams  []ParameterInfo
	QueryParams []ParameterInfo
	RequestBody *RequestBodyInfo
}

// ParameterInfo represents information about a parameter
type ParameterInfo struct {
	Name        string
	Description string
	Required    bool
	Schema      *base.Schema
}

// RequestBodyInfo represents information about the request body
type RequestBodyInfo struct {
	Description string
	Required    bool
	ContentType string
	Schema      *base.Schema
}

// Client represents an API client generated from an OpenAPI specification
type Client struct {
	spec           libopenapi.Document
	resolvedNode   *yaml.Node
	baseURL        string
	httpClient     *http.Client
	responseFormat ResponseFormat
	authConfig     AuthConfig

	// The spec is fixed for the lifetime of a client, so the operation index
	// is built once on first use. See operationLocations.
	operationIndexOnce sync.Once
	operationIndex     map[string]*operationLocation
	operationIndexErr  error
}

// ClientOption is a function that configures a Client
type ClientOption func(*Client)

// NewClient creates a new API client from an OpenAPI specification
func NewClient(specBytes []byte, baseURL string, options ...ClientOption) (*Client, error) {
	// Parse the OpenAPI specification
	config := &datamodel.DocumentConfiguration{
		AllowFileReferences:   false,
		AllowRemoteReferences: false,
		BaseURL:               nil,
		RemoteURLHandler:      nil,
	}
	doc, err := libopenapi.NewDocumentWithConfiguration(specBytes, config)
	if err != nil {
		return nil, err
	}

	// Validate the specification
	if err := validateSpec(doc); err != nil {
		return nil, fmt.Errorf("invalid OpenAPI specification: %w", err)
	}

	// Create the client with default settings. Its HTTP client refuses
	// internal addresses (netguard), as every client whose destination
	// comes from stored configuration does: a tool's spec can be a community
	// submission. WithAllowInternalHost exempts the tool's own host.
	client := &Client{
		spec:           doc,
		httpClient:     netguard.Exemption{}.HTTPClient(time.Second * 30),
		responseFormat: ResponseFormatDefault,
	}

	if err := client.parseSecuritySchemes(); err != nil {
		return nil, err
	}

	// If baseURL is not provided, try to get it from the spec
	if baseURL == "" {
		baseURL, err = getBaseURLFromSpec(doc)
		if err != nil {
			return nil, err
		}
	}

	client.baseURL = baseURL

	// Apply any custom options
	for _, option := range options {
		option(client)
	}

	return client, nil
}

func validateSpec(doc libopenapi.Document) error {
	model, err := doc.BuildV3Model()
	if err != nil {
		return fmt.Errorf("failed to build V3 model: %v", err)
	}

	// Check OpenAPI version
	if model.Model.Version != "3.0.0" && !strings.HasPrefix(model.Model.Version, "3.") {
		return fmt.Errorf("unsupported OpenAPI version: %s. Only version 3.x is supported", model.Model.Version)
	}

	// Check for valid servers entry
	if len(model.Model.Servers) == 0 {
		return fmt.Errorf("specification must have at least one valid servers entry")
	}

	// Check for SecuritySchemes
	// if model.Model.Components == nil || model.Model.Components.SecuritySchemes == nil || model.Model.Components.SecuritySchemes.Len() == 0 {
	// 	return fmt.Errorf("specification must have at least one SecuritySchema entry")
	// }

	// Validate SecuritySchemes

	if (model.Model.Components != nil) &&
		(model.Model.Components.SecuritySchemes != nil) &&
		(model.Model.Components.SecuritySchemes.Len() > 0) {

		hasValidAuthScheme := false
		for pair := model.Model.Components.SecuritySchemes.First(); pair != nil; pair = pair.Next() {
			scheme := pair.Value()
			switch scheme.Type {
			case "apiKey":
				hasValidAuthScheme = true
			case "http":
				if scheme.Scheme == "bearer" || scheme.Scheme == "basic" {
					hasValidAuthScheme = true
				}
			}
		}
		if !hasValidAuthScheme {
			return fmt.Errorf("specification must have at least one supported authentication type (apiKey, bearer, or basic)")
		}
	}

	// Check all paths for operationID
	if model.Model.Paths != nil && model.Model.Paths.PathItems != nil {
		for pair := model.Model.Paths.PathItems.First(); pair != nil; pair = pair.Next() {
			pathItem := pair.Value()
			if pathItem == nil {
				continue
			}
			operations := []*v3.Operation{
				pathItem.Get, pathItem.Post, pathItem.Put, pathItem.Delete,
				pathItem.Options, pathItem.Head, pathItem.Patch, pathItem.Trace,
			}
			for _, op := range operations {
				if op != nil && op.OperationId == "" {
					return fmt.Errorf("all operations must have an operationID")
				}
			}
		}
	}

	return nil
}

// SpecBaseURL is the base URL a client of specBytes calls (its first
// server), the host a tool's "Allow internal host" switch exempts; "" when
// the spec does not parse or names no server.
func SpecBaseURL(specBytes []byte) string {
	doc, err := libopenapi.NewDocumentWithConfiguration(specBytes, &datamodel.DocumentConfiguration{})
	if err != nil {
		return ""
	}
	u, _ := getBaseURLFromSpec(doc)
	return u
}

func getBaseURLFromSpec(doc libopenapi.Document) (string, error) {
	model, err := doc.BuildV3Model()
	if err != nil {
		return "", fmt.Errorf("failed to build V3 model: %v", err)
	}

	if len(model.Model.Servers) > 0 {
		// Use the first server URL
		return model.Model.Servers[0].URL, nil
	}

	return "", fmt.Errorf("no server URL found in the OpenAPI specification")
}

func WithResponseFormat(format ResponseFormat) ClientOption {
	return func(c *Client) {
		c.responseFormat = format
	}
}

// WithHTTPClient sets a custom HTTP client
func WithHTTPClient(httpClient *http.Client) ClientOption {
	return func(c *Client) {
		c.httpClient = httpClient
	}
}

// WithAllowInternalHost applies the tool's "Allow internal host" switch: on,
// the tool's own API host (the base URL) may be an internal address; the
// internal-address block stays on for any other host, redirects included.
// It replaces the client's HTTP client, keeping its timeout, so apply it
// before WithHTTPClient if both are used.
func WithAllowInternalHost(allow bool) ClientOption {
	return func(c *Client) {
		if allow {
			c.httpClient = netguard.ExemptionFor(true, c.baseURL).HTTPClient(c.httpClient.Timeout)
		}
	}
}

// WithTimeout sets a custom timeout for the HTTP client
func WithTimeout(timeout time.Duration) ClientOption {
	return func(c *Client) {
		c.httpClient.Timeout = timeout
	}
}

func WithAuth(schemeName string, credentials interface{}) ClientOption {
	return func(c *Client) {
		setAuth := false
		for i, scheme := range c.authConfig.Schemes {
			if scheme.Name == schemeName {
				slog.Info("universalclient", "security-schema", schemeName)
				switch creds := credentials.(type) {
				case string:
					switch scheme.Method {
					case AuthBearer, AuthApiKey:
						c.authConfig.Schemes[i].Token = creds
					case AuthBasic:
						parts := strings.SplitN(creds, ":", 2)
						if len(parts) == 2 {
							c.authConfig.Schemes[i].Username = parts[0]
							c.authConfig.Schemes[i].Password = parts[1]
						}
					}
					// Add more cases if needed for different credential types
				}
				setAuth = true
				break
			}
		}

		if !setAuth {
			// search the other way around, by type
			for i, scheme := range c.authConfig.Schemes {
				if scheme.Method == AuthApiKey || scheme.Method == AuthBearer {
					c.authConfig.Schemes[i].Token = credentials.(string)
					break
				}
			}
		}
	}
}

func (c *Client) GetAuthSchemes() []AuthScheme {
	return c.authConfig.Schemes
}

func (c *Client) GetSpec() libopenapi.Document {
	return c.spec
}

func (c *Client) GetInputSpecForOperation(operationId string) (map[string]interface{}, error) {
	operation, _, _, err := c.findOperation(operationId)
	if err != nil {
		return nil, err
	}

	schemas := c.buildParametersSchema(operation)
	return schemas, nil
}

// CallOperation is CallOperationWithContext with a background context. Callers
// that have a request or session context should pass it, so the outbound call
// is cancelled with its caller and carries the caller's trace context.
func (c *Client) CallOperation(operationId string, params map[string][]string, payload map[string]interface{}, headers map[string][]string) (interface{}, error) {
	return c.CallOperationWithContext(context.Background(), operationId, params, payload, headers)
}

// CallOperationWithContext invokes operationId over HTTP. The request is bound
// to ctx, and the W3C trace context in ctx (if any) is injected into the
// outbound headers so the tool backend can continue the caller's trace.
func (c *Client) CallOperationWithContext(ctx context.Context, operationId string, params map[string][]string, payload map[string]interface{}, headers map[string][]string) (interface{}, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	// Find the operation in the OpenAPI document
	operation, path, method, err := c.findOperation(operationId)
	if err != nil {
		return nil, err
	}

	// Construct the URL
	url, err := c.constructURL(path, params)
	if err != nil {
		return nil, err
	}

	// Prepare the request body
	var body io.Reader
	// Only set body for methods that typically accept a body and when payload has content
	if payload != nil && len(payload) > 0 && method != "GET" && method != "HEAD" && method != "OPTIONS" {
		jsonBody, err := json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal payload: %w", err)
		}
		body = bytes.NewBuffer(jsonBody)
	}

	// Create the request
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	// Continue the caller's trace into the tool (unless
	// AGENT_TRACING_PROPAGATE_HTTP_UPSTREAMS is off). Done before the
	// caller's own headers are applied so an explicit traceparent from a
	// filter wins.
	if tracing.PropagateToHTTPUpstreams() {
		tracing.InjectOutgoing(ctx, req.Header)
	}

	// Set headers
	for k, v := range headers {
		req.Header[k] = v
	}
	// Caller-supplied baggage is reduced to the allowlist like injected
	// baggage (decision Q11), and a caller's tracestate is not forwarded.
	tracing.FilterTraceContext(req.Header)

	// Set content type if not provided
	if _, ok := req.Header["Content-Type"]; !ok && payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	// Apply authentication
	for _, scheme := range c.authConfig.Schemes {
		// A key that did not resolve is never sent as the reference text.
		for _, cred := range []string{scheme.Token, scheme.Username, scheme.Password} {
			if err := secrets.CheckCredential(cred); err != nil {
				return nil, fmt.Errorf("tool auth %q: %w", scheme.Name, err)
			}
		}
		switch scheme.Method {
		case AuthBearer:
			slog.Info("universalclient", "set auth", "bearer")
			req.Header.Set("Authorization", "Bearer "+scheme.Token)
		case AuthBasic:
			slog.Info("universalclient", "set auth", "basic")
			req.SetBasicAuth(scheme.Username, scheme.Password)
		case AuthApiKey:
			if scheme.ApiKeyIn == "header" {
				slog.Info("universalclient", "set auth header", scheme.ApiKeyName)
				req.Header.Set(scheme.ApiKeyName, scheme.Token)
			} else if scheme.ApiKeyIn == "query" {
				slog.Info("universalclient", "set query", scheme.ApiKeyName)
				q := req.URL.Query()
				q.Add(scheme.ApiKeyName, scheme.Token)
				req.URL.RawQuery = q.Encode()
			}
			// Add more cases as needed
		}
	}

	// Send the request
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to send request: %w", err)
	}
	defer resp.Body.Close()

	// Check for successful status code
	if resp.StatusCode < 200 || resp.StatusCode >= 401 {
		// somethig wrong with auth
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("request failed with status code: %v error: %v", string(body), resp.StatusCode)
	}

	// Parse the response
	return c.parseResponse(resp, operation)
}

// operationLocation records where an operation lives in the spec, so a lookup
// by operation ID does not have to walk the document.
type operationLocation struct {
	operation  *v3.Operation
	path       string
	method     string          // upper-case HTTP method, e.g. "GET"
	pathParams []*v3.Parameter // parameters the path item declares for all its operations
}

// pathItemOperations returns a path item's operations paired with their HTTP
// method. The order is fixed rather than map iteration order so that a spec
// which reuses an operation ID resolves to the same operation on every run.
func pathItemOperations(pathItem *v3.PathItem) []operationLocation {
	return []operationLocation{
		{operation: pathItem.Get, method: http.MethodGet},
		{operation: pathItem.Post, method: http.MethodPost},
		{operation: pathItem.Put, method: http.MethodPut},
		{operation: pathItem.Delete, method: http.MethodDelete},
		{operation: pathItem.Options, method: http.MethodOptions},
		{operation: pathItem.Head, method: http.MethodHead},
		{operation: pathItem.Patch, method: http.MethodPatch},
		{operation: pathItem.Trace, method: http.MethodTrace},
	}
}

// operationLocations returns the operation-ID index, building it on first use.
//
// This used to be a scan of every path item on every lookup. Both AsTool and
// the MCP annotation lookup call findOperation once per operation, so building
// an MCP server for a tool with N operations over an M-operation spec walked
// the document O(N*M) times. The spec cannot change after NewClient, so one
// pass is enough and every later lookup is a map hit.
//
// The returned map is shared and must be treated as read-only by callers.
func (c *Client) operationLocations() (map[string]*operationLocation, error) {
	c.operationIndexOnce.Do(func() {
		model, err := c.spec.BuildV3Model()
		if err != nil {
			c.operationIndexErr = fmt.Errorf("failed to build V3 model: %v", err)
			return
		}

		index := make(map[string]*operationLocation)
		for pair := model.Model.Paths.PathItems.First(); pair != nil; pair = pair.Next() {
			path := pair.Key()

			for _, entry := range pathItemOperations(pair.Value()) {
				if entry.operation == nil || entry.operation.OperationId == "" {
					continue
				}
				// Operation IDs are unique within a spec. If one is duplicated
				// anyway, the first occurrence wins, as the old scan did.
				if _, exists := index[entry.operation.OperationId]; exists {
					continue
				}

				index[entry.operation.OperationId] = &operationLocation{
					operation:  entry.operation,
					path:       path,
					method:     entry.method,
					pathParams: pair.Value().Parameters,
				}
			}
		}

		c.operationIndex = index
	})

	return c.operationIndex, c.operationIndexErr
}

// DeclaredHeaders returns the headers an operation declares as header
// parameters (its own, or its path's), keyed by canonical name; any other
// header in headers is dropped. Callers apply it to headers a client or a
// model supplied, before the tool's input filters run, so a header the spec
// never asked for (X-Forwarded-For, an identity or tenant header) cannot
// reach the tool. Headers the gateway or a filter sets afterwards are not
// affected. The W3C trace context headers traceparent and baggage are kept
// too: the call reduces them as it does any caller's (tracestate dropped,
// baggage limited to the allowlist), so a caller can continue its trace.
func (c *Client) DeclaredHeaders(operationId string, headers map[string][]string) (map[string][]string, error) {
	if len(headers) == 0 {
		return headers, nil
	}
	index, err := c.operationLocations()
	if err != nil {
		return nil, err
	}
	location, ok := index[operationId]
	if !ok {
		return nil, fmt.Errorf("operation not found: %s", operationId)
	}
	declared := map[string]bool{"Traceparent": true, "Baggage": true}
	for _, params := range [][]*v3.Parameter{location.pathParams, location.operation.Parameters} {
		for _, param := range params {
			if param != nil && strings.EqualFold(param.In, "header") && param.Name != "" {
				declared[http.CanonicalHeaderKey(param.Name)] = true
			}
		}
	}
	kept := make(map[string][]string, len(headers))
	for k, v := range headers {
		if name := http.CanonicalHeaderKey(k); declared[name] {
			kept[name] = append(kept[name], v...)
		}
	}
	return kept, nil
}

func (c *Client) findOperation(operationId string) (*v3.Operation, string, string, error) {
	index, err := c.operationLocations()
	if err != nil {
		return nil, "", "", err
	}

	location, ok := index[operationId]
	if !ok {
		return nil, "", "", fmt.Errorf("operation not found: %s", operationId)
	}

	return location.operation, location.path, location.method, nil
}

func (c *Client) constructURL(path string, params map[string][]string) (string, error) {
	// Replace path parameters
	for k, v := range params {
		if strings.Contains(path, fmt.Sprintf("{%s}", k)) {
			path = strings.ReplaceAll(path, fmt.Sprintf("{%s}", k), url.PathEscape(v[0]))
			delete(params, k)
		}
	}

	// Add query parameters
	u, err := url.Parse(c.baseURL + path)
	if err != nil {
		return "", fmt.Errorf("failed to parse URL: %w", err)
	}
	q := u.Query()
	for k, v := range params {
		for _, vv := range v {
			q.Add(k, vv)
		}
	}
	u.RawQuery = q.Encode()

	return u.String(), nil
}

func (c *Client) parseResponse(resp *http.Response, operation *v3.Operation) (interface{}, error) {
	contentType := resp.Header.Get("Content-Type")
	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}

	responseSchema := c.getResponseSchema(operation, resp.StatusCode)
	if responseSchema == nil {
		// default to text response
		c.responseFormat = ResponseFormatDefault
		contentType = "text/text"
	}

	switch c.responseFormat {
	case ResponseFormatJSON:
		return c.parseJSONResponse(responseBody, responseSchema)
	case ResponseFormatXML:
		return c.parseXMLResponse(responseBody, responseSchema)
	default:
		switch {
		case strings.HasPrefix(contentType, "application/json"):
			return c.parseJSONResponse(responseBody, responseSchema)
		case strings.HasPrefix(contentType, "application/xml"):
			return c.parseXMLResponse(responseBody, responseSchema)
		case strings.HasPrefix(contentType, "text/"):
			return string(responseBody), nil
		default:
			return responseBody, nil
		}
	}
}

func (c *Client) getResponseSchema(operation *v3.Operation, statusCode int) *base.SchemaProxy {
	if operation.Responses == nil {
		return nil
	}

	statusCodeStr := fmt.Sprintf("%d", statusCode)
	var response *v3.Response

	// Check for the specific status code
	if operation.Responses.Codes != nil {
		var ok bool
		response, ok = operation.Responses.Codes.Get(statusCodeStr)
		if !ok {
			response, _ = operation.Responses.Codes.Get("default")
		}
	}

	// If not found, check for default response
	if response == nil {
		response = operation.Responses.Default
	}

	if response == nil || response.Content == nil {
		return nil
	}

	// Prefer JSON schema, fallback to any available schema
	for _, mediaType := range []string{"application/json", "*/*"} {
		if content, ok := response.Content.Get(mediaType); ok && content.Schema != nil {
			return content.Schema
		}
	}

	return nil
}

func (c *Client) parseJSONResponse(data []byte, schema *base.SchemaProxy) (interface{}, error) {
	if c.responseFormat == ResponseFormatJSON {
		return string(data), nil
	}

	var result interface{}

	// Get the actual schema from the proxy
	actualSchema := schema.Schema()

	if actualSchema == nil || len(actualSchema.Type) == 0 {
		// If we can't get the actual schema or it has no type, default to map[string]interface{}
		result = make(map[string]interface{})
	} else {
		// Use the first type in the slice as the primary type
		primaryType := actualSchema.Type[0]
		switch primaryType {
		case "object":
			result = make(map[string]interface{})
		case "array":
			result = make([]interface{}, 0)
		case "string":
			result = ""
		case "number", "integer":
			result = 0.0
		case "boolean":
			result = false
		default:
			// For unknown types, fall back to map[string]interface{}
			result = make(map[string]interface{})
		}
	}

	if err := json.Unmarshal(data, &result); err != nil {
		return nil, fmt.Errorf("failed to parse JSON response: %w", err)
	}

	// Additional type checking and conversion could be done here if needed
	// For example, handling "null" type or multiple types

	return result, nil
}

func (c *Client) parseXMLResponse(data []byte, schema *base.SchemaProxy) (interface{}, error) {
	if c.responseFormat == ResponseFormatXML {
		return string(data), nil
	}

	// XML parsing is more complex and may require a custom implementation
	// For now, we'll use a simple map[string]interface{} approach
	var result interface{}

	// Get the actual schema from the proxy
	actualSchema := schema.Schema()

	if actualSchema != nil && len(actualSchema.Type) > 0 {
		// Use the first type in the slice as the primary type
		primaryType := actualSchema.Type[0]
		switch primaryType {
		case "object":
			result = make(map[string]interface{})
		case "array":
			result = make([]interface{}, 0)
		default:
			// For other types, we'll still use map[string]interface{} as XML usually represents structured data
			result = make(map[string]interface{})
		}
	} else {
		// Default to map[string]interface{} if no schema or type is provided
		result = make(map[string]interface{})
	}

	if err := xml.Unmarshal(data, &result); err != nil {
		return nil, fmt.Errorf("failed to parse XML response: %w", err)
	}

	return result, nil
}

// OperationBinding describes how an operation is bound to HTTP, along with the
// scalar vendor extensions declared on it. Callers that need to reason about an
// operation's effects - the MCP bridge derives its tool annotations this way -
// need the method, which is otherwise only visible inside findOperation.
type OperationBinding struct {
	OperationID string
	Method      string // upper-case HTTP method, e.g. "GET"
	Path        string // templated path, e.g. "/rate/{base}/{quote}"

	// Extensions holds the operation's x-* extensions whose value is a scalar,
	// keyed by the lower-cased extension name including the "x-" prefix.
	Extensions map[string]string
}

// GetOperationBinding returns the HTTP binding for an operation ID.
func (c *Client) GetOperationBinding(operationId string) (*OperationBinding, error) {
	operation, path, method, err := c.findOperation(operationId)
	if err != nil {
		return nil, err
	}

	binding := &OperationBinding{
		OperationID: operationId,
		Method:      strings.ToUpper(method),
		Path:        path,
		Extensions:  map[string]string{},
	}

	if operation.Extensions != nil {
		for pair := operation.Extensions.First(); pair != nil; pair = pair.Next() {
			node := pair.Value()
			if node == nil || node.Kind != yaml.ScalarNode {
				continue
			}
			binding.Extensions[strings.ToLower(pair.Key())] = node.Value
		}
	}

	return binding, nil
}

func (c *Client) ListOperations() ([]string, error) {
	model, err := c.spec.BuildV3Model()
	if err != nil {
		return nil, fmt.Errorf("failed to build V3 model: %v", err)
	}

	operations := []string{}
	pathItems := model.Model.Paths.PathItems

	for pair := pathItems.First(); pair != nil; pair = pair.Next() {
		pathItem := pair.Value()

		methods := []*v3.Operation{
			pathItem.Get,
			pathItem.Post,
			pathItem.Put,
			pathItem.Delete,
			pathItem.Options,
			pathItem.Head,
			pathItem.Patch,
			pathItem.Trace,
		}

		for _, op := range methods {
			if op != nil && op.OperationId != "" {
				operations = append(operations, op.OperationId)
			}
		}
	}

	return operations, nil
}

// GetOperationInputs returns the expected inputs for a given operation ID
func (c *Client) GetOperationInputs(operationId string) (*OperationInputs, error) {
	operation, _, _, err := c.findOperation(operationId)
	if err != nil {
		return nil, err
	}

	inputs := &OperationInputs{
		PathParams:  []ParameterInfo{},
		QueryParams: []ParameterInfo{},
	}

	// Process parameters
	for _, param := range operation.Parameters {
		info := ParameterInfo{
			Name:        param.Name,
			Description: param.Description,
			Required:    *param.Required,
			Schema:      param.Schema.Schema(),
		}

		switch param.In {
		case "path":
			inputs.PathParams = append(inputs.PathParams, info)
		case "query":
			inputs.QueryParams = append(inputs.QueryParams, info)
		}
	}

	// Process request body
	if operation.RequestBody != nil {
		inputs.RequestBody = &RequestBodyInfo{
			Description: operation.RequestBody.Description,
			Required:    *operation.RequestBody.Required,
		}

		// Assume JSON content type for simplicity
		if content, ok := operation.RequestBody.Content.Get("application/json"); ok {
			inputs.RequestBody.ContentType = "application/json"
			inputs.RequestBody.Schema = content.Schema.Schema()
		}

	}

	return inputs, nil
}

func (c *Client) parseSecuritySchemes() error {
	model, err := c.spec.BuildV3Model()
	if err != nil {
		return fmt.Errorf("failed to build V3 model: %v", err)
	}

	if model.Model.Components == nil || model.Model.Components.SecuritySchemes == nil {
		return nil // No security schemes defined
	}

	c.authConfig.Schemes = []AuthScheme{} // Initialize or reset the schemes

	for pair := model.Model.Components.SecuritySchemes.First(); pair != nil; pair = pair.Next() {
		name := pair.Key()
		scheme := pair.Value()

		authScheme := AuthScheme{
			Name: name,
		}

		switch scheme.Type {
		case "http":
			if scheme.Scheme == "bearer" {
				authScheme.Method = AuthBearer
			} else if scheme.Scheme == "basic" {
				authScheme.Method = AuthBasic
			}
		case "apiKey":
			authScheme.Method = AuthApiKey
			authScheme.ApiKeyName = scheme.Name
			authScheme.ApiKeyIn = scheme.In
		case "oauth2":
			authScheme.Method = AuthOAuth2
			// You might want to store additional OAuth2 details here
		// Add more cases for other auth types as needed
		default:
			// Log unknown scheme type
			continue
		}

		c.authConfig.Schemes = append(c.authConfig.Schemes, authScheme)
	}

	return nil
}

// GetSupportedAuthSchemes returns information about the authentication schemes
// supported by the API as defined in the OpenAPI specification.
func (c *Client) GetSupportedAuthSchemes() []AuthSchemeInfo {
	var schemes []AuthSchemeInfo

	for _, scheme := range c.authConfig.Schemes {
		info := AuthSchemeInfo{
			Name: scheme.Name,
		}

		switch scheme.Method {
		case AuthBearer:
			info.Type = "HTTP Bearer"
			info.Description = "Use a Bearer token for authentication"
		case AuthBasic:
			info.Type = "HTTP Basic"
			info.Description = "Use Basic authentication with username and password"
		case AuthApiKey:
			info.Type = "API Key"
			info.Description = "Use an API key for authentication"
			info.In = scheme.ApiKeyIn
			info.KeyName = scheme.ApiKeyName
		case AuthOAuth2:
			info.Type = "OAuth2"
			info.Description = "Use OAuth2 for authentication"
		// Add more cases as needed
		default:
			info.Type = "Unknown"
			info.Description = "Unknown authentication type"
		}

		schemes = append(schemes, info)
	}

	return schemes
}

func (c *Client) AsTool(operations ...string) ([]llms.Tool, error) {
	if len(operations) == 0 {
		return nil, fmt.Errorf("at least one operation must be specified")
	}

	var tools []llms.Tool

	for _, operationID := range operations {
		operation, path, method, err := c.findOperation(operationID)
		if err != nil {
			return nil, fmt.Errorf("error finding operation %s: %w", operationID, err)
		}

		functionDef := &llms.FunctionDefinition{
			Name:        operationID,
			Description: c.getOperationDescription(operation, method, path),
			Parameters:  c.buildParametersSchema(operation),
		}

		tool := llms.Tool{
			Type:     "function",
			Function: functionDef,
		}

		tools = append(tools, tool)
	}

	return tools, nil
}

func (c *Client) getOperationDescription(operation *v3.Operation, method, path string) string {
	if operation.Description != "" {
		return operation.Description
	}

	if operation.Summary != "" {
		return operation.Summary
	}
	return fmt.Sprintf("%s %s", method, path)
}

func (c *Client) buildParametersSchema(operation *v3.Operation) map[string]interface{} {
	properties := make(map[string]interface{})
	required := []string{}

	for _, param := range operation.Parameters {
		if param == nil {
			continue
		}

		var schemaMap map[string]interface{}
		if param.Schema != nil {
			schemaMap = c.SchemaToMap(param.Schema.Schema())
		}
		if schemaMap == nil {
			// A parameter can describe its payload with `content` instead of
			// `schema`, and SchemaToMap returns nil for a nil schema.
			schemaMap = map[string]interface{}{}
		}

		// Authors normally put the guidance on the parameter object, not on
		// its schema, so prefer it and keep the schema description as the
		// fallback. Without this the description is lost and every parameter
		// reaches an MCP client with no explanation of what it is for.
		if param.Description != "" {
			schemaMap["description"] = param.Description
		}

		properties[param.Name] = schemaMap
		if param.Required == nil {
			continue
		}
		if *param.Required {
			required = append(required, param.Name)
		}
	}

	if operation.RequestBody != nil && operation.RequestBody.Content != nil {
		if content, ok := operation.RequestBody.Content.Get("application/json"); ok {
			properties["body"] = c.SchemaToMap(content.Schema.Schema())
			if operation.RequestBody.Required != nil && *operation.RequestBody.Required {
				required = append(required, "body")
			}
		}
	}

	r := map[string]interface{}{
		"type":       "object",
		"properties": properties,
		"required":   required,
	}

	// asJson, _ := json.MarshalIndent(r, "", "  ")
	// fmt.Println("======= TOOL SCHEMA =======")
	// fmt.Println(string(asJson))
	// fmt.Println("======= END  SCHEMA =======")

	return r
}

func (c *Client) SchemaToMap(schema *base.Schema) map[string]interface{} {
	if schema == nil {
		return nil
	}

	result := map[string]interface{}{}

	if len(schema.Type) > 0 {
		result["type"] = schema.Type[0]
	}

	if schema.Description != "" {
		result["description"] = schema.Description
	}

	if len(schema.Enum) > 0 {
		result["enum"] = schema.Enum
	}

	// Handle Items
	if schema.Items != nil && schema.Items.A != nil {
		result["items"] = c.SchemaToMap(schema.Items.A.Schema())
	}

	// Handle Properties
	if schema.Properties != nil && schema.Properties.Len() > 0 {
		properties := make(map[string]interface{})
		for pair := schema.Properties.First(); pair != nil; pair = pair.Next() {
			properties[pair.Key()] = c.SchemaToMap(pair.Value().Schema())
		}
		if len(properties) > 0 {
			result["properties"] = properties
		}
	}

	if len(schema.Required) > 0 {
		result["required"] = schema.Required
	}

	// Handle additional properties
	if schema.AdditionalProperties != nil {
		if schema.AdditionalProperties.B {
			result["additionalProperties"] = true
		} else if schema.AdditionalProperties.A != nil {
			result["additionalProperties"] = c.SchemaToMap(schema.AdditionalProperties.A.Schema())
		}
	}

	// Handle allOf, oneOf, anyOf
	if len(schema.AllOf) > 0 {
		allOf := make([]interface{}, len(schema.AllOf))
		for i, s := range schema.AllOf {
			allOf[i] = c.SchemaToMap(s.Schema())
		}
		result["allOf"] = allOf
	}

	if len(schema.OneOf) > 0 {
		oneOf := make([]interface{}, len(schema.OneOf))
		for i, s := range schema.OneOf {
			oneOf[i] = c.SchemaToMap(s.Schema())
		}
		result["oneOf"] = oneOf
	}

	if len(schema.AnyOf) > 0 {
		anyOf := make([]interface{}, len(schema.AnyOf))
		for i, s := range schema.AnyOf {
			anyOf[i] = c.SchemaToMap(s.Schema())
		}
		result["anyOf"] = anyOf
	}

	// Add other fields as needed (e.g., format, default, etc.)
	if schema.Format != "" {
		result["format"] = schema.Format
	}

	return result
}

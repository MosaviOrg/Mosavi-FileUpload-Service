package requestutil

import (
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/model/res"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/log"
	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/schnorr"
)

// MossApiReqHeaderParse generates the request headers from the parameters
func MossApiReqHeaderParse(env config.Env, method, path, userAgent string, data map[string]interface{}) (map[string]string, error) {
	timeStampUrl := fmt.Sprintf("%s%s", env.Basic.MossApiBaseUrl, env.Basic.MossApiTimeStampPath)
	timestamp, err := getTimeStamp(timeStampUrl, env.Basic.MossApiRequestPubkey)
	if err != nil {
		return nil, fmt.Errorf("failed to get timestamp: %w", err)
	}
	dataStr, err := jsonStringify(sortObjectKeys(data))
	if err != nil {
		return nil, fmt.Errorf("failed to stringify data: %v", err)
	}

	reqHeaders := map[string]string{
		"Pubkey":     env.Basic.MossApiRequestPubkey,
		"Timestamp":  timestamp,
		"User-Agent": userAgent,
	}
	if userAgent == "" {
		delete(reqHeaders, "User-Agent")
	}

	sortedData := map[string]string{
		"Method": method,
		"Path":   path,
		"Data":   dataStr,
	}
	for key, value := range sortedData {
		reqHeaders[key] = value
	}

	// Generate the signature parameters
	signParams := genSignParamsMD5(reqHeaders, env.Basic.MossApiRequestToken)

	// Generate the signature with the token and prikey
	sign, err := signMessage(signParams, env.Basic.MossApiRequestPrikey)
	if err != nil {
		return nil, fmt.Errorf("failed to sign message: %v", err)
	}

	// Add the signature to the headers
	headers := map[string]string{
		"Pubkey":    env.Basic.MossApiRequestPubkey,
		"Sign":      sign,
		"Timestamp": timestamp,
	}

	return headers, nil
}

// getTimeStamp gets the timestamp
func getTimeStamp(url, pubkey string) (string, error) {
	client := &http.Client{Timeout: 10 * time.Second}

	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return "", fmt.Errorf("failed to create request: %w", err)
	}

	// Set the request headers
	req.Header.Set("pubkey", pubkey)
	req.Header.Set("Content-Type", "application/json")

	// Send the request
	resp, err := client.Do(req)
	if err != nil {
		// %w keeps the *url.Error, so that log.SafeErr can drop the URL when the caller logs it.
		return "", fmt.Errorf("failed to send request: %w", err)
	}
	defer func(Body io.ReadCloser) {
		if err := Body.Close(); err != nil {
			log.Debugf("[MossApi] failed to close the timestamp response body: %s", log.SafeErr(err))
		}
	}(resp.Body)

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("expected status 200, got: %d", resp.StatusCode)
	}

	// Parse the response data
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("failed to read response body: %v", err)
	}

	var responseData res.TimeStampResp
	if err := json.Unmarshal(body, &responseData); err != nil {
		return "", fmt.Errorf("failed to unmarshal response: %v", err)
	}

	// Extract the timestamp
	timestamp := responseData.Data.Timestamp

	return strconv.FormatInt(timestamp, 10), nil
}

// jsonStringify serializes any Go value to a JSON string
func jsonStringify(v interface{}) (string, error) {
	bytes, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(bytes), nil
}

// signMessage signs the message with the private key
func signMessage(message string, privateKey string) (string, error) {
	// Convert the private key from a hex string to a byte array
	privateKeyBytes, err := hex.DecodeString(privateKey)
	if err != nil {
		// The hex error text names the offending byte of the key, so it is not passed on.
		return "", fmt.Errorf("the request-signing private key is not valid hex")
	}
	// Generate the private key object from the private key bytes
	privKey, _ := btcec.PrivKeyFromBytes(privateKeyBytes)

	// Convert the message to bytes and compute its SHA-256 hash
	messageBytes := []byte(message)
	hash := sha256.Sum256(messageBytes)

	// Sign the hash with the Schnorr signature algorithm
	signature, err := schnorr.Sign(privKey, hash[:])
	if err != nil {
		return "", err
	}

	// Serialize the signature to bytes and convert it to a hex string
	signatureBytes := signature.Serialize()
	signatureHex := hex.EncodeToString(signatureBytes)

	return signatureHex, nil
}

// sortObjectKeys sorts the keys of the object
func sortObjectKeys(data map[string]interface{}) map[string]interface{} {
	sortedData := make(map[string]interface{})
	keys := make([]string, 0, len(data))

	// Get the keys and sort them
	for key := range data {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	// Build a new sorted object for each key
	for _, key := range keys {
		sortedData[key] = data[key]
	}
	return sortedData
}

// genSignParamsMD5 generates the md5 value from the parameter object and the API key
func genSignParamsMD5(obj map[string]string, apiKey string) string {
	// Sort the keys of the map
	keys := make([]string, 0, len(obj))
	for key := range obj {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	// Build the query string
	var queryString strings.Builder
	for _, key := range keys {
		queryString.WriteString(fmt.Sprintf("%s=%v&", key, obj[key]))
	}

	// Append the API key
	queryString.WriteString(fmt.Sprintf("Token=%s", apiKey))

	// Generate the MD5 hash
	hash := md5.Sum([]byte(queryString.String()))
	return hex.EncodeToString(hash[:])
}

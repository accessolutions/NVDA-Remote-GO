package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"strconv"
)

var errNotJSONObject = errors.New("the message is not a JSON object")

// addOrigin adds the identifier of the sender to a message. Nearly every message
// relayed goes through here, so the field is inserted in the text rather than
// decoding and writing the whole message again. This also leaves the rest
// exactly as the sender wrote it.
func addOrigin(message []byte, id int) ([]byte, error) {
	text := bytes.TrimSpace(message)
	if len(text) < 2 || text[0] != '{' || !json.Valid(text) {
		return message, errNotJSONObject
	}
	if bytes.IndexByte(text, '\n') >= 0 || bytes.Contains(text, []byte(`"origin"`)) {
		// A line feed ends the message in the historic protocol, and a field
		// which exists already has to be replaced.
		return JsonAdd(text, "origin", id)
	}
	fields := bytes.TrimSpace(text[1 : len(text)-1])
	result := make([]byte, 0, len(fields)+32)
	result = append(result, '{')
	result = append(result, fields...)
	if len(fields) > 0 {
		result = append(result, ',')
	}
	result = append(result, `"origin":`...)
	result = strconv.AppendInt(result, int64(id), 10)
	return append(result, '}'), nil
}

func JsonAdd(data []byte, key string, value interface{}) ([]byte, error) {
	decode := make(map[string]interface{})
	decErr := json.Unmarshal(data, &decode)
	if decErr != nil {
		return data, decErr
	}
	if decode == nil {
		// "null" is valid JSON, and leaves no map to write to.
		return data, errNotJSONObject
	}
	decode[key] = value
	new_data, encErr := json.Marshal(decode)
	if encErr != nil {
		return data, encErr
	}
	return new_data, nil
}

func Encode(data interface{}) ([]byte, error) {
	return json.Marshal(data)
}

func Decode(data []byte) (Data, error) {
	decode := Data{}
	decErr := json.Unmarshal(data, &decode)
	if decErr != nil {
		return decode, decErr
	}
	return decode, nil
}

func cfg_read(d []byte, c *Cfg) error {
	return json.Unmarshal(d, c)
}

func cfg_write(c *Cfg) ([]byte, error) {
	return json.MarshalIndent(c, "", "	")
}

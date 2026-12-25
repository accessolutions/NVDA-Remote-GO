package server

import (
	"errors"
	"strconv"
	"strings"
	"time"
)

var command = make(map[string]func(*Client, *Data))

func cmd_exists(cmd string) bool {
	_, exists := command[cmd]
	return exists
}

func cmd_add(cmd string, cfunc func(*Client, *Data)) {
	command[cmd] = cfunc
}

func cmd_exec(c *Client, db *Data) error {
	cmd := db.Type
	if cmd == "" {
		return errors.New("Invalid parameters received, a command cannot be blank.")
	}
	if !cmd_exists(cmd) {
		return errors.New("The command " + cmd + " does not exist.")
	}
	command[cmd](c, db)
	return nil
}

func init() {
	cmd_add("join", func(c *Client, db *Data) {
		if c.GetChannel() != nil {
			enc, encerr := Encode(Data{
				Type:  "error",
				Error: "already_joined",
			})
			if encerr == nil {
				c.Send(enc)
				return
			} else {
				Log(LOG_DEBUG, "JSON encoding error for client "+strconv.Itoa(c.GetID())+"\r\n"+encerr.Error())
				return
			}
		}
		var password string
		var locked bool
		db.Channel, password, locked = getChannelParams(db.Channel)
		if db.Channel == "" {
			enc, encerr := Encode(Data{
				Type:  "error",
				Error: "invalid_parameters",
			})
			if encerr == nil {
				c.Send(enc)
				return
			} else {
				Log(LOG_DEBUG, "JSON encoding error for client "+strconv.Itoa(c.GetID())+"\r\n"+encerr.Error())
				return
			}
		}

		// Blocks decided from the dashboard apply to one address on one channel, so
		// they can only be checked here, once the channel is known. The connection is
		// closed rather than answered: a blocked machine has nothing more to say.
		if reason := joinRefusal(c.GetIP(), db.Channel); reason != "" {
			Log(LOG_CONNECTION, "Client "+strconv.Itoa(c.GetID())+" was refused: "+reason+".")
			c.Close()
			return
		}

		if !joinGuesses.allow(addressKey(c.GetIP()), db.Channel, FindChannel(db.Channel) != nil, time.Now()) {
			Log(LOG_INFO, "Warning: "+c.GetIP()+" has tried too many keys where nobody was waiting. It has to wait before trying others.")
			c.Close()
			return
		}

		c.SetConnectionType(db.ConnectionType)
		JoinChannel(db.Channel, password, locked, c)
	})

	cmd_add("protocol_version", func(c *Client, db *Data) {
		if db.Version <= 0 {
			Log(LOG_DEBUG, "Client "+strconv.Itoa(c.GetID())+" has tried to register an invalid version number.")
			enc, encerr := Encode(Data{
				Type:  "error",
				Error: "invalid_parameters",
			})
			if encerr == nil {
				c.Send(enc)
				return
			} else {
				Log(LOG_DEBUG, "JSON encoding error for client "+strconv.Itoa(c.GetID()))
				return
			}
		}
		c.SetVersion(db.Version)
		Log(LOG_DEBUG, "Client "+strconv.Itoa(c.GetID())+" has set protocol version "+strconv.Itoa(db.Version)+".")
	})

	cmd_add("generate_key", func(c *Client, db *Data) {
		key := gen_key()
		enc, encerr := Encode(Data{
			Type: "generate_key",
			Key:  key,
		})
		if encerr != nil {
			Log(LOG_DEBUG, "JSON encoding error for client "+strconv.Itoa(c.GetID()))
			return
		}
		c.Send(enc)
		Log(LOG_DEBUG, "Client "+strconv.Itoa(c.GetID())+" has generated a key: "+key)
		time.Sleep(time.Second)
		c.Close()
	})

	cmd_add("capabilities", func(c *Client, db *Data) {
		if !ScreenShareEnabled() {
			return
		}
		capabilities := filterCapabilities(db.Capabilities)
		c.SetCapabilities(capabilities)
		Log(LOG_DEBUG, "Client "+strconv.Itoa(c.GetID())+" advertised capabilities: "+strings.Join(capabilities, ", "))
	})
}

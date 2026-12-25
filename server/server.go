package server

import (
	"bytes"
	"strconv"
	"sync"
)

var (
	sl         sync.Mutex
	EndMessage byte = '\n'
	lastID     int  = 0
	clients    map[*Client]struct{}
	channels   map[string]*ClientChannel
)

func AddClient(c *Client) {
	sl.Lock()
	lastID++
	c.SetID(lastID)
	if clients == nil {
		clients = make(map[*Client]struct{})
	}
	clients[c] = struct{}{}
	ip := c.GetIP()
	Log(LOG_CONNECTION, "Client "+strconv.Itoa(lastID)+" has connected from "+ip)
	sl.Unlock()
	if AdminEnabled() {
		requestGeoLocation(ip)
		recordHistoryConnection(c)
	}
}

func FindClient(c *Client) bool {
	sl.Lock()
	defer sl.Unlock()
	if clients == nil {
		return false
	}
	_, exists := clients[c]
	return exists
}

func RemoveClient(c *Client) {
	if !FindClient(c) {
		Log(LOG_DEBUG, "Client "+strconv.Itoa(c.GetID())+" is already disconnected.")
		return
	}
	cc := c.GetChannel()
	if AdminEnabled() {
		finishHistoryConnection(c)
	}
	if cc != nil {
		cc.Remove(c)
	}
	sl.Lock()
	defer sl.Unlock()
	Log(LOG_CONNECTION, "Client "+strconv.Itoa(c.GetID())+" has disconnected.")
	delete(clients, c)
	if len(clients) == 0 {
		clients = nil
		Log(LOG_DEBUG, "There are no clients connected to the server.")
	}
}

// JoinChannel puts a client in the channel of the given name, creating it when
// needed. Two clients arriving together get the same channel, and a client
// arriving while the last member leaves gets a new one.
func JoinChannel(name, password string, locked bool, c *Client) {
	for !findOrCreateChannel(name, password, locked).Add(c, password) {
		// The channel closed in the meantime: the next lookup replaces it.
	}
}

func findOrCreateChannel(name, password string, locked bool) *ClientChannel {
	sl.Lock()
	defer sl.Unlock()
	if cc, exists := channels[name]; exists && !cc.isClosed() {
		return cc
	}
	if channels == nil {
		channels = make(map[string]*ClientChannel)
	}
	logstr := "Channel " + name + " has been created."
	if locked {
		logstr += " This is a locked channel. "
		if password != "" {
			logstr += "Clients can control a computer with the password " + password
		} else {
			logstr += "No computers can be controlled on this channel."
		}
	}
	Log(LOG_CHANNEL, logstr)
	cc := newClientChannel(name, password, locked)
	channels[name] = cc
	return cc
}

func FindChannel(name string) *ClientChannel {
	sl.Lock()
	defer sl.Unlock()
	if channels == nil {
		return nil
	}
	c, exists := channels[name]
	if !exists {
		return nil
	}
	return c
}

// removeChannel forgets a closed channel, unless another one has already taken
// its name.
func removeChannel(name string, cc *ClientChannel) {
	sl.Lock()
	defer sl.Unlock()
	if channels[name] != cc {
		return
	}
	delete(channels, name)
	Log(LOG_CHANNEL, "Channel "+name+" has been removed.")
	if len(channels) == 0 {
		channels = nil
		Log(LOG_DEBUG, "There are no channels on the server.")
	}
}

// snapshotClients returns a copy of the list of currently connected client
// pointers together with the number of active channels. The server lock is only
// held while copying the map, so the (potentially locking) client getters can be
// called safely by the caller without holding the server lock.
func snapshotClients() ([]*Client, int) {
	sl.Lock()
	defer sl.Unlock()
	list := make([]*Client, 0, len(clients))
	for c := range clients {
		list = append(list, c)
	}
	return list, len(channels)
}

// MessageReceived handles one message. It reports false when the connection must
// be closed.
func MessageReceived(c *Client, pmsg []byte) bool {
	var err error
	id := c.GetID()
	if !FindClient(c) {
		Log_error("A client object was not found from the connection receiving a message, number " + strconv.Itoa(id) + ". Unexpected behavior encountered. Closing connection.")
		return false
	}
	cc := c.GetChannel()
	if cc != nil {
		if HandleScreenShare(c, cc, pmsg) {
			return true
		}
		if sendOrigin {
			pmsg, err = addOrigin(pmsg, id)
			if err != nil {
				Log(LOG_DEBUG, "Error adding origin to message from client "+strconv.Itoa(id)+".\r\n"+err.Error()+"\r\nSending to all clients without origin field.")
				if bytes.IndexByte(pmsg, '\n') >= 0 {
					return true // It would be read as several messages.
				}
			}
		}
		cc.SendOthers(pmsg, c)
		return true
	}
	authErr := Authorize(c, pmsg)
	if authErr != nil {
		Log(LOG_DEBUG, "Authorization failure for client "+strconv.Itoa(id)+".\r\n"+authErr.Error())
		return false
	}
	return true
}

func Authorize(c *Client, data []byte) error {
	decode, err := Decode(data)
	if err != nil {
		return err
	}
	return cmd_exec(c, &decode)
}

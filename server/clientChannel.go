package server

import (
	"sort"
	"strconv"
	"strings"
	"sync"
)

const (
	connTypeSlave  string = "slave"
	connTypeMaster string = "master"
)

type ClientChannel struct {
	sync.Mutex
	name          string
	password      string
	locked        bool
	closed        bool // The last member left; nobody can join anymore.
	ClientsAll    map[int]*Client
	ClientsMaster map[int]*Client
	ClientsSlave  map[int]*Client
}

func (c *ClientChannel) Lmotd(ctype, name, password string) string {
	msg := "This is a locked channel. Name: " + name + "\n"
	switch ctype {
	case connTypeSlave:
		msg += "No one will be able to control your computer"
		if c.password != "" {
			msg += " unless they authenticate"
			if password == c.password {
				msg += " with the password " + c.password
			} else {
				msg += "."
			}
		} else {
			msg += "."
		}
	case connTypeMaster:
		if (c.password != "" && password != c.password) || (c.password == "") {
			msg += "You won't be able to control any computers connected to this channel."
		}
		if c.password == password && c.password != "" {
			msg += "You are authorized to control any computer connected to this channel. Authorized with password " + c.password
		}
	}
	if !c.locked {
		return ""
	} else {
		return msg
	}
}

// Add puts a client in the channel. It reports false when the channel has closed
// in the meantime, in which case the client was not added.
func (c *ClientChannel) Add(client *Client, password string) bool {
	defer c.Unlock()
	c.Lock()
	if c.closed {
		return false
	}
	auth := false
	client.SetAuthorized(false)
	id := client.GetID()
	connection := client.GetConnectionType()
	if c.locked {
		if password == c.password && c.password != "" {
			client.SetAuthorized(true)
			auth = true
		}
	} else {
		client.SetAuthorized(true)
		auth = true
	}
	clients := c.ClientsAll
	lmotd := c.Lmotd(connection, c.name, password)
	switch connection {
	case connTypeMaster:
		_, exists := c.ClientsMaster[id]
		if exists {
			break
		}
		c.ClientsMaster[id] = client
	case connTypeSlave:
		_, exists := c.ClientsSlave[id]
		if exists {
			break
		}
		c.ClientsSlave[id] = client
	}
	_, exists := c.ClientsAll[id]
	if exists {
		return true
	}
	c.ClientsAll[id] = client
	client.SetChannel(c)
	updateHistoryClient(client)
	scdb := Data{
		Type:    "client_joined",
		Channel: c.name,
		ID:      id,
		Client: &ClientData{
			ID:             id,
			ConnectionType: connection,
			Capabilities:   client.GetCapabilities(),
		},
	}
	enc, encerr := Encode(scdb)
	if encerr == nil {
		c.sendAll(enc, client)
	} else {
		Log(LOG_DEBUG, "Error encoding JSON for client "+strconv.Itoa(id)+" while trying to add them to channel "+c.name+"\r\n"+encerr.Error())
	}

	scdb.Type = "channel_joined"
	scdb.Origin = id
	scdb.ID = 0
	scdb.Client = nil
	if len(clients) > 0 {
		scdb.UserIds = make([]int, 0, len(clients))
		scdb.Clients = make([]ClientData, 0, len(clients))
		var ctype string
		for cid, cc := range clients {
			if cid == id {
				continue
			}
			ctype = cc.GetConnectionType()
			scdb.UserIds = append(scdb.UserIds, cid)
			scdb.Clients = append(scdb.Clients, ClientData{
				ID:             cid,
				ConnectionType: ctype,
				Capabilities:   cc.GetCapabilities(),
			})
		}
		if len(scdb.UserIds) == 0 {
			scdb.UserIds = nil
			scdb.Clients = nil
		} else if len(scdb.UserIds) > 1 {
			sort.Ints(scdb.UserIds)
			sort.SliceStable(scdb.Clients,
				func(i, j int) bool {
					return scdb.Clients[i].ID < scdb.Clients[j].ID
				})
		}
	}
	enc, encerr = Encode(scdb)
	if encerr == nil {
		client.Send(enc)
	}
	if motd != "" || lmotd != "" {
		mdb := Data{
			Type:              "motd",
			Motd:              motd,
			MotdAlwaysDisplay: motdAlwaysDisplay,
		}
		if lmotd != "" {
			if mdb.Motd == "" {
				mdb.Motd = lmotd
			} else {
				mdb.Motd = lmotd + "\n" + mdb.Motd
			}
			mdb.MotdAlwaysDisplay = true
		}
		enc, encerr = Encode(mdb)
		if encerr == nil {
			client.Send(enc)
		}
	}
	logstr := "Client " + strconv.Itoa(id) + " has joined channel " + c.name
	if connection != "" {
		logstr += " as a " + connection + ". "
		if auth {
			logstr += "This client is authorized to control other computers"
		} else {
			logstr += "This client is not authorized to control other computers"
		}
	}
	Log(LOG_CHANNEL, logstr+".")
	return true
}

// Remove takes a client out of the channel, and closes the channel when it was
// the last one.
func (c *ClientChannel) Remove(client *Client) {
	if c.remove(client) {
		removeChannel(c.name, c)
	}
}

func (c *ClientChannel) remove(client *Client) bool {
	defer c.Unlock()
	c.Lock()
	id := client.GetID()
	if _, exists := c.ClientsAll[id]; !exists {
		return false
	}
	delete(c.ClientsMaster, id)
	delete(c.ClientsSlave, id)
	delete(c.ClientsAll, id)
	client.ClearChannel()
	scdb := Data{
		Type:   "client_left",
		ID:     id,
		Origin: id,
		Client: &ClientData{
			ID:             id,
			ConnectionType: client.GetConnectionType(),
		},
	}
	enc, encerr := Encode(scdb)
	if encerr == nil {
		c.sendAll(enc, client)
	}
	Log(LOG_CHANNEL, "Client "+strconv.Itoa(id)+" has left channel "+c.name)
	// Closing under the same lock as the last departure leaves no moment where a
	// newcomer could join a channel about to disappear.
	c.closed = len(c.ClientsAll) == 0
	return c.closed
}

func (c *ClientChannel) isClosed() bool {
	c.Lock()
	defer c.Unlock()
	return c.closed
}

// sendAll sends a message to everyone but the given client. The caller must hold
// the lock, which is safe because Client.Send never blocks.
func (c *ClientChannel) sendAll(msg []byte, client *Client) {
	for _, sc := range c.ClientsAll {
		if client != nil && client == sc {
			continue
		}
		sc.Send(msg)
	}
}

// SendOthers relays a message to the other side of the channel. The members are
// walked under the lock: Go stops the whole process when a map changes while it
// is being read.
func (c *ClientChannel) SendOthers(msg []byte, client *Client) {
	if client == nil {
		return
	}
	connection := client.GetConnectionType()
	auth := client.GetAuthorized()
	c.Lock()
	defer c.Unlock()
	var clients map[int]*Client
	switch connection {
	case connTypeMaster:
		clients = c.ClientsSlave
	case connTypeSlave:
		clients = c.ClientsMaster
	default:
		clients = c.ClientsAll
	}
	if len(clients) == 0 {
		if connection == connTypeMaster {
			client.Send([]byte("{\"type\":\"nvda_not_connected\"}"))
		}
		return
	}
	// Only a controlled computer may speak without authorization. Any other role,
	// known or not, reaches controlled computers and needs the password.
	if connection != connTypeSlave && !auth {
		return
	}
	for _, sc := range clients {
		if sc == client {
			continue
		}
		sc.Send(msg)
	}
}

func (c *ClientChannel) Name() string {
	c.Lock()
	defer c.Unlock()
	return c.name
}

// FindClientByID returns the client holding the given id within this channel,
// or nil when no such client is connected to it.
func (c *ClientChannel) FindClientByID(id int) *Client {
	c.Lock()
	defer c.Unlock()
	client, exists := c.ClientsAll[id]
	if !exists {
		return nil
	}
	return client
}

func newClientChannel(name, password string, locked bool) *ClientChannel {
	return &ClientChannel{
		name:          name,
		locked:        locked,
		password:      password,
		ClientsAll:    make(map[int]*Client),
		ClientsMaster: make(map[int]*Client),
		ClientsSlave:  make(map[int]*Client),
	}
}

func getChannelParams(name string) (string, string, bool) {
	password := ""
	locked := false
	fl := "lock_"
	fp := "__password__"
	li := strings.Index(name, fl)
	pi := strings.Index(name, fp)
	if li == -1 && pi == -1 {
		return name, password, locked
	}
	if li == 0 {
		name = name[len(fl):]
		locked = true
		pi = strings.Index(name, fp)
	}
	if pi > 0 {
		password = name[(pi + len(fp)):]
		name = name[:pi]
		locked = true
	}
	return name, password, locked
}

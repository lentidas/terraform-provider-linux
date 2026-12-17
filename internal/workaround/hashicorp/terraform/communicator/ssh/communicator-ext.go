package ssh

import (
	"errors"
	"net"

	"github.com/hashicorp/terraform/terraform"
)

func NewNoPty(s *terraform.InstanceState) (*Communicator, error) {
	c, err := New(s)
	if c != nil && c.config != nil {
		c.config.noPty = true
	}
	return c, err
}

func (c *Communicator) Dial(n string, addr string) (net.Conn, error) {
	c.lock.Lock()
	client := c.client
	c.lock.Unlock()
	if client == nil {
		return nil, errors.New("ssh client is not connected")
	}
	return client.Dial(n, addr)
}

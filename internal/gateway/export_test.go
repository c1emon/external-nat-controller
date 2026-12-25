package gateway

import "time"

func (c *Client) TestClock(now func() time.Time) { c.now = now }

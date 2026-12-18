package main

import (
	"slices"
	"strings"
	"sync"
	"time"
)

type cacheEntry[T any] struct {
	value     T
	expiresAt time.Time
}

// slackCache keeps short-lived snapshots of channels, messages, threads, and searches
// so switching tabs/channels in the sidebar and WebView is instantaneous.
type slackCache struct {
	mu       sync.RWMutex
	ttl      time.Duration
	channels map[string]cacheEntry[ChannelPage]
	byID     map[string]Channel
	messages map[string]cacheEntry[MessagePage]
	threads  map[string]cacheEntry[MessagePage]
	searches map[string]cacheEntry[SearchPage]
}

func newSlackCache(ttl time.Duration) *slackCache {
	if ttl <= 0 {
		ttl = 120 * time.Second
	}
	return &slackCache{
		ttl:      ttl,
		channels: map[string]cacheEntry[ChannelPage]{},
		byID:     map[string]Channel{},
		messages: map[string]cacheEntry[MessagePage]{},
		threads:  map[string]cacheEntry[MessagePage]{},
		searches: map[string]cacheEntry[SearchPage]{},
	}
}

func (c *slackCache) SetTTL(ttl time.Duration) {
	if ttl <= 0 {
		ttl = 120 * time.Second
	}
	c.mu.Lock()
	c.ttl = ttl
	c.mu.Unlock()
}

func (c *slackCache) Clear() {
	c.mu.Lock()
	c.channels = map[string]cacheEntry[ChannelPage]{}
	c.byID = map[string]Channel{}
	c.messages = map[string]cacheEntry[MessagePage]{}
	c.threads = map[string]cacheEntry[MessagePage]{}
	c.searches = map[string]cacheEntry[SearchPage]{}
	c.mu.Unlock()
}

func (c *slackCache) GetChannels(key string) (ChannelPage, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	ent, ok := c.channels[key]
	if !ok || time.Now().After(ent.expiresAt) {
		return ChannelPage{}, false
	}
	cp := ent.value
	cp.Channels = slices.Clone(cp.Channels)
	return cp, true
}

func (c *slackCache) PutChannels(key string, page ChannelPage) {
	c.mu.Lock()
	defer c.mu.Unlock()
	cp := page
	cp.Channels = slices.Clone(page.Channels)
	c.channels[key] = cacheEntry[ChannelPage]{
		value:     cp,
		expiresAt: time.Now().Add(c.ttl),
	}
	for _, ch := range page.Channels {
		if ch.ID != "" {
			c.byID[ch.ID] = ch
		}
	}
}

func (c *slackCache) LookupChannel(idOrName string) (Channel, bool) {
	target := strings.TrimPrefix(strings.TrimSpace(idOrName), "#")
	c.mu.RLock()
	defer c.mu.RUnlock()
	if ch, ok := c.byID[target]; ok {
		return ch, true
	}
	for _, ch := range c.byID {
		if strings.EqualFold(ch.Name, target) {
			return ch, true
		}
	}
	return Channel{}, false
}

func (c *slackCache) GetMessages(channelID string) (MessagePage, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	ent, ok := c.messages[channelID]
	if !ok || time.Now().After(ent.expiresAt) {
		return MessagePage{}, false
	}
	cp := ent.value
	cp.Messages = slices.Clone(cp.Messages)
	return cp, true
}

func (c *slackCache) PutMessages(channelID string, page MessagePage) {
	c.mu.Lock()
	defer c.mu.Unlock()
	cp := page
	cp.Messages = slices.Clone(page.Messages)
	c.messages[channelID] = cacheEntry[MessagePage]{
		value:     cp,
		expiresAt: time.Now().Add(c.ttl),
	}
	if page.ChannelName != "" && channelID != "" {
		if existing, ok := c.byID[channelID]; ok {
			if existing.Name == "" || existing.Name == channelID {
				existing.Name = page.ChannelName
				c.byID[channelID] = existing
			}
		} else {
			c.byID[channelID] = Channel{ID: channelID, Name: page.ChannelName, Kind: "public"}
		}
	}
}

func (c *slackCache) InvalidateChannel(channelID string) {
	c.mu.Lock()
	delete(c.messages, channelID)
	c.mu.Unlock()
}

func (c *slackCache) GetThread(channelID, threadTS string) (MessagePage, bool) {
	key := channelID + ":" + threadTS
	c.mu.RLock()
	defer c.mu.RUnlock()
	ent, ok := c.threads[key]
	if !ok || time.Now().After(ent.expiresAt) {
		return MessagePage{}, false
	}
	cp := ent.value
	cp.Messages = slices.Clone(cp.Messages)
	return cp, true
}

func (c *slackCache) PutThread(channelID, threadTS string, page MessagePage) {
	key := channelID + ":" + threadTS
	c.mu.Lock()
	defer c.mu.Unlock()
	cp := page
	cp.Messages = slices.Clone(page.Messages)
	c.threads[key] = cacheEntry[MessagePage]{
		value:     cp,
		expiresAt: time.Now().Add(c.ttl),
	}
}

func (c *slackCache) InvalidateThread(channelID, threadTS string) {
	key := channelID + ":" + threadTS
	c.mu.Lock()
	delete(c.threads, key)
	c.mu.Unlock()
}

func (c *slackCache) GetSearch(query string) (SearchPage, bool) {
	key := strings.ToLower(strings.TrimSpace(query))
	c.mu.RLock()
	defer c.mu.RUnlock()
	ent, ok := c.searches[key]
	if !ok || time.Now().After(ent.expiresAt) {
		return SearchPage{}, false
	}
	cp := ent.value
	cp.Hits = slices.Clone(cp.Hits)
	return cp, true
}

func (c *slackCache) PutSearch(query string, page SearchPage) {
	key := strings.ToLower(strings.TrimSpace(query))
	c.mu.Lock()
	defer c.mu.Unlock()
	cp := page
	cp.Hits = slices.Clone(page.Hits)
	c.searches[key] = cacheEntry[SearchPage]{
		value:     cp,
		expiresAt: time.Now().Add(c.ttl),
	}
}

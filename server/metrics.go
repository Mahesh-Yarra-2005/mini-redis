package server

import (
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"mini-redis/resp"
)

// Metrics tracks server activity without locking.
type Metrics struct {
	totalConnections atomic.Uint64
	activeClients    atomic.Int64
	totalCommands    atomic.Uint64
	keyspaceHits     atomic.Uint64
	keyspaceMisses   atomic.Uint64
	authFailures     atomic.Uint64
	startTime        time.Time
}

func newMetrics() Metrics {
	return Metrics{
		startTime: time.Now(),
	}
}

// info formats operational statistics in Redis-standard format.
func (s *Server) info(args []string) resp.Reply {
	if len(args) > 2 {
		return wrongArgs(args[0])
	}
	section := "all"
	if len(args) == 2 {
		section = strings.ToLower(args[1])
	}

	var sb strings.Builder

	includeServer := section == "all" || section == "default" || section == "server"
	includeClients := section == "all" || section == "default" || section == "clients"
	includeStats := section == "all" || section == "default" || section == "stats"
	includePersist := section == "all" || section == "default" || section == "persistence"
	includeKeyspace := section == "all" || section == "default" || section == "keyspace"

	if includeServer {
		uptime := int64(time.Since(s.metrics.startTime).Seconds())
		port := s.port
		if port == "" {
			port = "8080"
		}
		sb.WriteString("# Server\r\n")
		sb.WriteString("redis_version:mini-redis-1.0\r\n")
		sb.WriteString(fmt.Sprintf("process_id:%d\r\n", os.Getpid()))
		sb.WriteString(fmt.Sprintf("uptime_in_seconds:%d\r\n", uptime))
		sb.WriteString(fmt.Sprintf("uptime_in_days:%d\r\n", uptime/86400))
		sb.WriteString(fmt.Sprintf("tcp_port:%s\r\n", port))
		sb.WriteString("\r\n")
	}

	if includeClients {
		sb.WriteString("# Clients\r\n")
		sb.WriteString(fmt.Sprintf("connected_clients:%d\r\n", max(s.metrics.activeClients.Load(), 0)))
		sb.WriteString(fmt.Sprintf("total_connections_received:%d\r\n", s.metrics.totalConnections.Load()))
		sb.WriteString("\r\n")
	}

	if includeStats {
		hits := s.metrics.keyspaceHits.Load()
		misses := s.metrics.keyspaceMisses.Load()
		total := hits + misses
		var hitRatio float64
		if total > 0 {
			hitRatio = float64(hits) / float64(total)
		}
		sb.WriteString("# Stats\r\n")
		sb.WriteString(fmt.Sprintf("total_commands_processed:%d\r\n", s.metrics.totalCommands.Load()))
		sb.WriteString(fmt.Sprintf("keyspace_hits:%d\r\n", hits))
		sb.WriteString(fmt.Sprintf("keyspace_misses:%d\r\n", misses))
		sb.WriteString(fmt.Sprintf("keyspace_hit_ratio:%.2f\r\n", hitRatio))
		sb.WriteString(fmt.Sprintf("auth_failures:%d\r\n", s.metrics.authFailures.Load()))
		sb.WriteString("\r\n")
	}

	if includePersist {
		sb.WriteString("# Persistence\r\n")
		aofEnabled := 0
		if s.aof != nil {
			aofEnabled = 1
		}
		sb.WriteString(fmt.Sprintf("aof_enabled:%d\r\n", aofEnabled))
		sb.WriteString(fmt.Sprintf("aof_fsync:%s\r\n", s.fsync))
		var aofSize int64
		if s.aofPath != "" {
			if fi, err := os.Stat(s.aofPath); err == nil {
				aofSize = fi.Size()
			}
		}
		sb.WriteString(fmt.Sprintf("aof_current_size:%d\r\n", aofSize))
		sb.WriteString("\r\n")
	}

	if includeKeyspace {
		shards := 1
		if sc, ok := s.cache.(interface{ ShardCount() int }); ok {
			shards = sc.ShardCount()
		}
		sb.WriteString("# Keyspace\r\n")
		sb.WriteString(fmt.Sprintf("keys:%d\r\n", s.cache.KeyCount()))
		sb.WriteString(fmt.Sprintf("shards:%d\r\n", shards))
		sb.WriteString("\r\n")
	}

	return resp.BulkString(sb.String())
}

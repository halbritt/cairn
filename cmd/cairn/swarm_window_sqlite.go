package main

import (
	"bytes"
	"encoding/binary"
	"math"
	"strings"
)

// Lookups for SQLite stores of other clients than Antigravity, on the same
// read-only page reader (swarmAgyReading): the schema entries by name, the
// columns of a table from its CREATE TABLE text, a row by a text key through
// the index of a TEXT PRIMARY KEY, and real values.

// swarmSQLiteEntry is a row of the schema table.
type swarmSQLiteEntry struct {
	table string
	root  uint32
	sql   string // empty for an index that SQLite made for a constraint
}

// schemaEntries returns the named schema entries. Text longer than limit, or
// an entry that names no root page, refuses the store.
func (r *swarmAgyReading) schemaEntries(names map[string]bool, limit int64) (map[string]swarmSQLiteEntry, error) {
	found := make(map[string]swarmSQLiteEntry)
	err := r.rows(1, 0, make(map[uint32]bool), func(record *swarmAgyRecord) error {
		columns, err := record.columns(5)
		if err != nil {
			return err
		}
		name, ok, err := record.text(columns[1], 128)
		if err != nil || !ok || !names[name] {
			return err
		}
		table, ok, err := record.text(columns[2], 128)
		if err != nil {
			return err
		}
		root, rooted, err := record.integer(columns[3])
		if err != nil {
			return err
		}
		if !ok || !rooted || root < 2 || root > math.MaxUint32 {
			return swarmAgyBadSchema
		}
		sql := ""
		if columns[4].kind != 0 {
			if sql, ok, err = record.text(columns[4], limit); err != nil {
				return err
			}
			if !ok {
				return swarmAgyBadSchema
			}
		}
		found[name] = swarmSQLiteEntry{table: table, root: uint32(root), sql: sql}
		return nil
	})
	return found, err
}

// swarmSQLiteColumns returns the column names of a CREATE TABLE text in their
// order, with the ones that ALTER TABLE added at its end. It refuses a table
// without row keys and a text it cannot split.
func swarmSQLiteColumns(sql string) ([]string, bool) {
	open, end := strings.IndexByte(sql, '('), strings.LastIndexByte(sql, ')')
	if !strings.HasPrefix(sql, "CREATE TABLE ") || open < 0 || end < open ||
		strings.Contains(strings.ToUpper(sql[end:]), "WITHOUT ROWID") {
		return nil, false
	}
	var names []string
	depth, quote, start := 0, byte(0), open+1
	for at := open + 1; at <= end; at++ {
		c := sql[at]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '`' || c == '\'':
			quote = c
		case c == '[':
			quote = ']'
		case c == '(':
			depth++
		case c == ')' && depth > 0:
			depth--
		case c == ',' && depth == 0, at == end:
			definition := strings.TrimSpace(sql[start:at])
			start = at + 1
			name, rest := swarmSQLiteName(definition)
			if name == "" {
				return nil, false
			}
			switch strings.ToUpper(name) {
			case "CONSTRAINT", "PRIMARY", "UNIQUE", "CHECK", "FOREIGN":
				if !strings.ContainsAny(definition[:len(definition)-len(rest)], "\"`[") {
					continue
				}
			}
			names = append(names, name)
		}
	}
	return names, quote == 0 && len(names) > 0
}

// swarmSQLiteName splits the leading name, quoted or not, from a column
// definition.
func swarmSQLiteName(definition string) (name, rest string) {
	if definition == "" {
		return "", ""
	}
	closing := map[byte]byte{'"': '"', '`': '`', '[': ']'}[definition[0]]
	if closing != 0 {
		end := strings.IndexByte(definition[1:], closing)
		if end < 0 {
			return "", ""
		}
		return definition[1 : 1+end], definition[2+end:]
	}
	end := strings.IndexAny(definition, " \t\r\n")
	if end < 0 {
		return definition, ""
	}
	return definition[:end], definition[end:]
}

// swarmSQLitePositions returns the position of each wanted column, or false
// when one is missing.
func swarmSQLitePositions(columns []string, wanted ...string) ([]int, bool) {
	positions := make([]int, len(wanted))
	for index, name := range wanted {
		positions[index] = -1
		for at, column := range columns {
			if strings.EqualFold(column, name) {
				positions[index] = at
				break
			}
		}
		if positions[index] < 0 {
			return nil, false
		}
	}
	return positions, true
}

// textKey returns the row key that an index on one text column gives for key,
// as SQLite makes for a TEXT PRIMARY KEY. Text compares byte by byte, which is
// SQLite's BINARY collation. Only as much of each entry is fetched as the
// comparison needs.
func (r *swarmAgyReading) textKey(page uint32, depth int, seen map[uint32]bool, key []byte) (int64, bool, error) {
	if depth > swarmAgyMaxDepth || seen[page] {
		return 0, false, swarmAgyBadPage
	}
	seen[page] = true
	node, err := r.node(page)
	if err != nil {
		return 0, false, err
	}
	if node.kind != swarmAgyIndexLeaf && node.kind != swarmAgyIndexInterior {
		return 0, false, swarmAgyBadPage
	}
	for index := 0; index < node.cells; index++ {
		cell, err := node.cell(index)
		if err != nil {
			return 0, false, err
		}
		var child uint32
		if node.kind == swarmAgyIndexInterior {
			if len(cell) < 4 {
				return 0, false, swarmAgyBadPage
			}
			child, cell = binary.BigEndian.Uint32(cell), cell[4:]
		}
		size, sized := swarmAgyVarint(cell)
		if sized == 0 {
			return 0, false, swarmAgyBadPage
		}
		record, err := r.record(cell[sized:], size, true)
		if err != nil {
			return 0, false, err
		}
		columns, err := record.columns(2)
		if err != nil {
			return 0, false, err
		}
		if columns[0].kind < 13 || columns[0].kind%2 == 0 {
			return 0, false, swarmAgyBadSchema
		}
		// The first len(key)+1 bytes decide the order against key.
		part := make([]byte, min(columns[0].size, int64(len(key))+1))
		if err := record.readAt(part, columns[0].offset); err != nil {
			return 0, false, err
		}
		switch order := bytes.Compare(key, part); {
		case order == 0:
			rowid, ok, err := record.integer(columns[1])
			if err != nil {
				return 0, false, err
			}
			if !ok {
				return 0, false, swarmAgyBadSchema
			}
			return rowid, true, nil
		case order < 0:
			// The left child of an interior entry holds the entries before it.
			if node.kind == swarmAgyIndexInterior {
				return r.textKey(child, depth+1, seen, key)
			}
			return 0, false, nil
		}
	}
	if node.kind == swarmAgyIndexInterior {
		return r.textKey(node.right, depth+1, seen, key)
	}
	return 0, false, nil
}

// real returns a column that holds a number as a float64.
func (record *swarmAgyRecord) real(column swarmAgyColumn) (float64, bool, error) {
	if column.kind == 7 {
		var raw [8]byte
		if err := record.readAt(raw[:], column.offset); err != nil {
			return 0, false, err
		}
		value := math.Float64frombits(binary.BigEndian.Uint64(raw[:]))
		return value, !math.IsNaN(value) && !math.IsInf(value, 0), nil
	}
	integer, ok, err := record.integer(column)
	return float64(integer), ok, err
}

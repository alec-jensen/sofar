package backup

import (
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

// Row is one transaction as an export shows it. Amounts are integer cents in the JSON and plain dollars with two
// decimals in CSV and OFX, so a spreadsheet and a bank-file reader both understand them.
type Row struct {
	ID          string   `json:"id"`
	Account     string   `json:"account"`
	AccountID   string   `json:"account_id"`
	Date        string   `json:"date"`
	Amount      int64    `json:"amount_cents"`
	Description string   `json:"description"`
	Payee       string   `json:"payee"`
	Memo        string   `json:"memo"`
	Category    string   `json:"category"`
	Tags        []string `json:"tags"`
	Note        string   `json:"note"`
	Pending     bool     `json:"pending"`
	Reviewed    bool     `json:"reviewed"`
	Currency    string   `json:"currency"`
}

// Filter narrows an export. Zero values mean everything.
type Filter struct {
	From, To  string // yyyy-mm-dd, inclusive
	AccountID string
}

// Transactions reads the rows to export, oldest first. Retired rows (replaced by the bank) are left out.
func Transactions(ctx context.Context, db *sql.DB, f Filter) ([]Row, error) {
	q := `SELECT x.id::text, a.name, a.id::text, to_char(x.posted_on,'YYYY-MM-DD'), x.amount, x.description, x.payee, x.memo,
	        coalesce(c.name,''), coalesce(o.tags,'{}'), coalesce(o.note,''), x.pending, o.reviewed_at IS NOT NULL, a.currency
	      FROM raw_transactions x JOIN accounts a ON a.id=x.account_id
	      LEFT JOIN transaction_overlays o ON o.raw_txn_id=x.id LEFT JOIN categories c ON c.id=o.category_id
	      WHERE x.retired_at IS NULL`
	var args []any
	add := func(cond string, v any) {
		args = append(args, v)
		q += fmt.Sprintf(" AND "+cond, len(args))
	}
	if f.From != "" {
		add("x.posted_on >= $%d::date", f.From)
	}
	if f.To != "" {
		add("x.posted_on <= $%d::date", f.To)
	}
	if f.AccountID != "" {
		add("x.account_id = $%d::uuid", f.AccountID)
	}
	rows, err := db.QueryContext(ctx, q+` ORDER BY x.posted_on, x.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Row
	for rows.Next() {
		var r Row
		var tags []byte
		if err = rows.Scan(&r.ID, &r.Account, &r.AccountID, &r.Date, &r.Amount, &r.Description, &r.Payee, &r.Memo, &r.Category, &tags, &r.Note, &r.Pending, &r.Reviewed, &r.Currency); err != nil {
			return nil, err
		}
		r.Tags = parseTextArray(string(tags))
		out = append(out, r)
	}
	return out, rows.Err()
}

// parseTextArray reads a Postgres text[] literal such as {a,"b c"}.
func parseTextArray(s string) []string {
	s = strings.TrimSpace(s)
	if len(s) < 2 || s[0] != '{' {
		return []string{}
	}
	s = s[1 : len(s)-1]
	out := []string{}
	var cur strings.Builder
	quoted, esc, had := false, false, false
	for _, c := range s {
		switch {
		case esc:
			cur.WriteRune(c)
			esc = false
		case c == '\\' && quoted:
			esc = true
		case c == '"':
			quoted, had = !quoted, true
		case c == ',' && !quoted:
			out = append(out, cur.String())
			cur.Reset()
			had = false
		default:
			cur.WriteRune(c)
			had = true
		}
	}
	if had || cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func dollars(c int64) string {
	sign := ""
	if c < 0 {
		sign, c = "-", -c
	}
	return fmt.Sprintf("%s%d.%02d", sign, c/100, c%100)
}

// sheetSafe stops a cell that a bank controlled from turning into a formula when the file is opened in a spreadsheet.
func sheetSafe(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}

// CSVHeader is the column order of the CSV export, and the order the generic importer reads back.
var CSVHeader = []string{"date", "amount", "description", "payee", "memo", "account", "category", "tags", "note", "pending", "reviewed", "id"}

// CSV writes the rows. Amounts are dollars, negative for money out.
func CSV(w io.Writer, rows []Row) error {
	cw := csv.NewWriter(w)
	cw.Write(CSVHeader)
	for _, r := range rows {
		amt := dollars(r.Amount) // a plain number, never prefixed, so it stays a number
		cw.Write([]string{r.Date, amt, sheetSafe(r.Description), sheetSafe(r.Payee), sheetSafe(r.Memo), sheetSafe(r.Account), sheetSafe(r.Category),
			sheetSafe(strings.Join(r.Tags, ";")), sheetSafe(r.Note), strconv.FormatBool(r.Pending), strconv.FormatBool(r.Reviewed), r.ID})
	}
	cw.Flush()
	return cw.Error()
}

// JSON writes the rows with the accounts and categories they refer to.
func JSON(ctx context.Context, db *sql.DB, w io.Writer, rows []Row) error {
	type named struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		Kind string `json:"kind,omitempty"`
	}
	read := func(q string) []named {
		out := []named{}
		rs, err := db.QueryContext(ctx, q)
		if err != nil {
			return out
		}
		defer rs.Close()
		for rs.Next() {
			var n named
			rs.Scan(&n.ID, &n.Name, &n.Kind)
			out = append(out, n)
		}
		return out
	}
	if rows == nil {
		rows = []Row{}
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", " ")
	return enc.Encode(map[string]any{
		"format": "sofar-export-1", "exported_at": time.Now().UTC().Format(time.RFC3339),
		"accounts":     read(`SELECT id::text, name, kind FROM accounts ORDER BY name`),
		"categories":   read(`SELECT id, name, '' FROM categories ORDER BY id`),
		"transactions": rows,
	})
}

func xmlEscape(s string) string {
	var b strings.Builder
	for _, c := range s {
		switch c {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		case '"':
			b.WriteString("&quot;")
		default:
			if c >= 32 || c == '\n' {
				b.WriteRune(c)
			}
		}
	}
	return b.String()
}

// OFX writes an OFX 2 bank statement per account, one STMTTRN per transaction. Pending rows are left out, as a bank's
// own file would.
func OFX(w io.Writer, rows []Row) error {
	now := time.Now().UTC().Format("20060102150405")
	fmt.Fprintf(w, "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<?OFX OFXHEADER=\"200\" VERSION=\"220\" SECURITY=\"NONE\" OLDFILEUID=\"NONE\" NEWFILEUID=\"NONE\"?>\n<OFX>\n<SIGNONMSGSRSV1><SONRS><STATUS><CODE>0</CODE><SEVERITY>INFO</SEVERITY></STATUS><DTSERVER>%s</DTSERVER><LANGUAGE>ENG</LANGUAGE></SONRS></SIGNONMSGSRSV1>\n<BANKMSGSRSV1>\n", now)
	var order []string
	by := map[string][]Row{}
	for _, r := range rows {
		if r.Pending {
			continue
		}
		if _, ok := by[r.AccountID]; !ok {
			order = append(order, r.AccountID)
		}
		by[r.AccountID] = append(by[r.AccountID], r)
	}
	for _, id := range order {
		l := by[id]
		cur := l[0].Currency
		if cur == "" {
			cur = "USD"
		}
		fmt.Fprintf(w, "<STMTTRNRS><TRNUID>1</TRNUID><STATUS><CODE>0</CODE><SEVERITY>INFO</SEVERITY></STATUS><STMTRS><CURDEF>%s</CURDEF><BANKACCTFROM><BANKID>sofar</BANKID><ACCTID>%s</ACCTID><ACCTTYPE>CHECKING</ACCTTYPE></BANKACCTFROM>\n<BANKTRANLIST><DTSTART>%s</DTSTART><DTEND>%s</DTEND>\n",
			xmlEscape(cur), xmlEscape(id), strings.ReplaceAll(l[0].Date, "-", ""), strings.ReplaceAll(l[len(l)-1].Date, "-", ""))
		for _, r := range l {
			kind := "DEBIT"
			if r.Amount > 0 {
				kind = "CREDIT"
			}
			name := r.Payee
			if name == "" {
				name = r.Description
			}
			if len(name) > 32 {
				name = name[:32]
			}
			fmt.Fprintf(w, "<STMTTRN><TRNTYPE>%s</TRNTYPE><DTPOSTED>%s</DTPOSTED><TRNAMT>%s</TRNAMT><FITID>%s</FITID><NAME>%s</NAME><MEMO>%s</MEMO></STMTTRN>\n",
				kind, strings.ReplaceAll(r.Date, "-", ""), dollars(r.Amount), xmlEscape(r.ID), xmlEscape(name), xmlEscape(r.Description))
		}
		fmt.Fprint(w, "</BANKTRANLIST></STMTRS></STMTTRNRS>\n")
	}
	_, err := fmt.Fprint(w, "</BANKMSGSRSV1>\n</OFX>\n")
	return err
}

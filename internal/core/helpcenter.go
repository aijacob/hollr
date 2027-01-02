package core

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"math"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/aijacob/hollr/internal/db"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
)

type Collection struct {
	ID          string `json:"id"`
	Slug        string `json:"slug"`
	Locale      string `json:"locale"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Icon        string `json:"icon"`
	Position    int    `json:"position"`
	Articles    int    `json:"articles"`
}

type Article struct {
	ID           string       `json:"id"`
	CollectionID string       `json:"collection_id"`
	Slug         string       `json:"slug"`
	Locale       string       `json:"locale"`
	GroupID      string       `json:"group_id"`
	Title        string       `json:"title"`
	Summary      string       `json:"summary"`
	Body         string       `json:"body"`
	HTML         string       `json:"html,omitempty"`
	Status       string       `json:"status"`
	AISource     bool         `json:"ai_source"`
	Views        int64        `json:"views"`
	Helpful      int64        `json:"helpful"`
	NotHelpful   int64        `json:"not_helpful"`
	Position     int          `json:"position"`
	CreatedAt    int64        `json:"created_at"`
	UpdatedAt    int64        `json:"updated_at"`
	Translations []ArticleRef `json:"translations,omitempty"`
}

type ArticleRef struct {
	Locale string `json:"locale"`
	Slug   string `json:"slug"`
	ID     string `json:"id"`
}

var slugRe = regexp.MustCompile(`[^\p{L}\p{N}]+`)

func slugify(s string) string {
	s = strings.Trim(slugRe.ReplaceAllString(strings.ToLower(strings.TrimSpace(s)), "-"), "-")
	if s == "" {
		s = randToken(4)
	}
	return truncate(s, 80)
}

func (a *App) ListCollections(ctx context.Context, locale string) ([]Collection, error) {
	q := `SELECT c.id, c.slug, c.locale, c.name, c.description, c.icon, c.position,
		(SELECT COUNT(*) FROM hc_articles a WHERE a.collection_id = c.id AND a.status = 'published') FROM hc_collections c`
	var args []any
	if locale != "" {
		q += ` WHERE c.locale = ?`
		args = append(args, locale)
	}
	rows, err := a.DB.Q(ctx, q+` ORDER BY c.position, c.name`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Collection{}
	for rows.Next() {
		var c Collection
		if err := rows.Scan(&c.ID, &c.Slug, &c.Locale, &c.Name, &c.Description, &c.Icon, &c.Position, &c.Articles); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (a *App) SaveCollection(ctx context.Context, actor Actor, c Collection) (*Collection, error) {
	c.Name = strings.TrimSpace(c.Name)
	if c.Name == "" {
		return nil, Invalid("Name the collection")
	}
	if c.Locale == "" {
		c.Locale = "en"
	}
	if c.Slug == "" {
		c.Slug = slugify(c.Name)
	} else {
		c.Slug = slugify(c.Slug)
	}
	var err error
	if c.ID == "" {
		c.ID = db.NewID()
		_, err = a.DB.X(ctx, `INSERT INTO hc_collections (id, slug, locale, name, description, icon, position, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			c.ID, c.Slug, c.Locale, c.Name, c.Description, c.Icon, c.Position, db.Now())
	} else {
		_, err = a.DB.X(ctx, `UPDATE hc_collections SET slug=?, locale=?, name=?, description=?, icon=?, position=? WHERE id=?`,
			c.Slug, c.Locale, c.Name, c.Description, c.Icon, c.Position, c.ID)
	}
	if isUnique(err) {
		return nil, Invalid("Another collection in this language already uses that URL")
	}
	if err != nil {
		return nil, err
	}
	a.Audit(ctx, actor, "collection.saved", "collection", c.ID, map[string]any{"name": c.Name})
	return &c, nil
}

func (a *App) DeleteCollection(ctx context.Context, actor Actor, id string) error {
	_, err := a.DB.X(ctx, `DELETE FROM hc_collections WHERE id = ?`, id)
	if err == nil {
		a.Audit(ctx, actor, "collection.deleted", "collection", id, nil)
	}
	return err
}

const articleCols = `id, COALESCE(collection_id, ''), slug, locale, group_id, title, summary, body, status, ai_source, views, helpful, not_helpful, position, created_at, updated_at`

func scanArticle(sc interface{ Scan(...any) error }) (*Article, error) {
	var x Article
	var ai int
	if err := sc.Scan(&x.ID, &x.CollectionID, &x.Slug, &x.Locale, &x.GroupID, &x.Title, &x.Summary, &x.Body, &x.Status, &ai,
		&x.Views, &x.Helpful, &x.NotHelpful, &x.Position, &x.CreatedAt, &x.UpdatedAt); err != nil {
		return nil, err
	}
	x.AISource = ai == 1
	return &x, nil
}

type ArticleFilter struct {
	Locale       string
	CollectionID string
	Status       string
	Query        string
}

func (a *App) ListArticles(ctx context.Context, f ArticleFilter) ([]*Article, error) {
	q := `SELECT ` + articleCols + ` FROM hc_articles WHERE 1=1`
	var args []any
	if f.Locale != "" {
		q += ` AND locale = ?`
		args = append(args, f.Locale)
	}
	if f.CollectionID != "" {
		q += ` AND collection_id = ?`
		args = append(args, f.CollectionID)
	}
	if f.Status != "" {
		q += ` AND status = ?`
		args = append(args, f.Status)
	}
	if s := strings.TrimSpace(f.Query); s != "" {
		like := db.Contains(db.FoldText(s))
		q += ` AND (` + a.DB.FoldLike("title") + ` OR ` + a.DB.FoldLike("body") + `)`
		args = append(args, like, like)
	}
	rows, err := a.DB.Q(ctx, q+` ORDER BY position, title`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Article{}
	for rows.Next() {
		x, err := scanArticle(rows)
		if err != nil {
			return nil, err
		}
		x.Body = "" // listings stay light
		out = append(out, x)
	}
	return out, rows.Err()
}

// GetArticle loads an article; drafts only when asked for.
func (a *App) GetArticle(ctx context.Context, id string, drafts bool) (*Article, error) {
	q := `SELECT ` + articleCols + ` FROM hc_articles WHERE id = ?`
	if !drafts {
		q += ` AND status = 'published'`
	}
	x, err := scanArticle(a.DB.Row(ctx, q, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	a.fillArticle(ctx, x, !drafts)
	return x, nil
}

func (a *App) GetArticleBySlug(ctx context.Context, locale, slug string) (*Article, error) {
	x, err := scanArticle(a.DB.Row(ctx, `SELECT `+articleCols+` FROM hc_articles WHERE locale = ? AND slug = ? AND status = 'published'`, locale, slug))
	if err != nil {
		return nil, ErrNotFound
	}
	a.fillArticle(ctx, x, true)
	return x, nil
}

// fillArticle adds the rendered body and the links to other languages, for
// readers only the published ones.
func (a *App) fillArticle(ctx context.Context, x *Article, published bool) {
	x.HTML = RenderMarkdown(x.Body)
	x.Translations = []ArticleRef{}
	q := `SELECT id, locale, slug FROM hc_articles WHERE group_id = ? AND id <> ?`
	if published {
		q += ` AND status = 'published'`
	}
	rows, err := a.DB.Q(ctx, q, x.GroupID, x.ID)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var r ArticleRef
		if rows.Scan(&r.ID, &r.Locale, &r.Slug) == nil {
			x.Translations = append(x.Translations, r)
		}
	}
}

var md = goldmark.New(goldmark.WithExtensions(extension.GFM))

// RenderMarkdown converts article Markdown to HTML. Raw HTML in the source is
// dropped (goldmark's default), so articles can't inject scripts.
func RenderMarkdown(src string) string {
	var buf bytes.Buffer
	if err := md.Convert([]byte(src), &buf); err != nil {
		return ""
	}
	return buf.String()
}

func (a *App) SaveArticle(ctx context.Context, actor Actor, x Article) (*Article, error) {
	x.Title = strings.TrimSpace(x.Title)
	if x.Title == "" {
		return nil, Invalid("Give the article a title")
	}
	if x.Locale == "" {
		x.Locale = "en"
	}
	if x.Slug == "" {
		x.Slug = slugify(x.Title)
	} else {
		x.Slug = slugify(x.Slug)
	}
	if x.Status != "published" {
		x.Status = "draft"
	}
	if x.GroupID == "" {
		x.GroupID = db.NewID()
	}
	var coll any
	if x.CollectionID != "" {
		coll = x.CollectionID
	}
	now := db.Now()
	var err error
	if x.ID == "" {
		x.ID = db.NewID()
		_, err = a.DB.X(ctx, `INSERT INTO hc_articles (id, collection_id, slug, locale, group_id, title, summary, body, status, ai_source,
			author_id, position, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			x.ID, coll, x.Slug, x.Locale, x.GroupID, x.Title, x.Summary, x.Body, x.Status, b2i(x.AISource), actor.ID, x.Position, now, now)
	} else {
		_, err = a.DB.X(ctx, `UPDATE hc_articles SET collection_id=?, slug=?, locale=?, group_id=?, title=?, summary=?, body=?, status=?, ai_source=?,
			position=?, updated_at=? WHERE id=?`, coll, x.Slug, x.Locale, x.GroupID, x.Title, x.Summary, x.Body, x.Status, b2i(x.AISource), x.Position, now, x.ID)
	}
	if isUnique(err) {
		return nil, Invalid("Another article in this language already uses that URL")
	}
	if err != nil {
		return nil, err
	}
	a.Audit(ctx, actor, "article.saved", "article", x.ID, map[string]any{"title": x.Title, "status": x.Status})
	return a.GetArticle(ctx, x.ID, true)
}

func (a *App) DeleteArticle(ctx context.Context, actor Actor, id string) error {
	_, err := a.DB.X(ctx, `DELETE FROM hc_articles WHERE id = ?`, id)
	if err == nil {
		a.Audit(ctx, actor, "article.deleted", "article", id, nil)
	}
	return err
}

func (a *App) ArticleViewed(ctx context.Context, id string) {
	_, _ = a.DB.X(ctx, `UPDATE hc_articles SET views = views + 1 WHERE id = ?`, id)
}

func (a *App) ArticleFeedback(ctx context.Context, id string, helpful bool) {
	col := "not_helpful"
	if helpful {
		col = "helpful"
	}
	_, _ = a.DB.X(ctx, `UPDATE hc_articles SET `+col+` = `+col+` + 1 WHERE id = ?`, id)
}

// ---- retrieval for search and the AI assistant ----

// normalizeText lowercases and folds Arabic letter variants so that, for
// example, "إشتراك" and "اشتراك" match.
func normalizeText(s string) string { return db.FoldText(s) }

var stopwords = map[string]bool{
	"the": true, "a": true, "an": true, "is": true, "are": true, "to": true, "of": true, "and": true, "or": true, "in": true,
	"on": true, "for": true, "it": true, "my": true, "i": true, "you": true, "how": true, "do": true, "can": true, "what": true,
	"with": true, "this": true, "that": true, "be": true, "me": true, "we": true, "our": true, "your": true, "at": true,
	"في": true, "من": true, "على": true, "الى": true, "عن": true, "هل": true, "كيف": true, "ما": true, "انا": true, "او": true,
}

func tokenize(s string) []string {
	s = normalizeText(s)
	f := strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
	out := f[:0]
	for _, w := range f {
		if len([]rune(w)) < 2 || stopwords[w] {
			continue
		}
		// Arabic definite article.
		if strings.HasPrefix(w, "ال") && len([]rune(w)) > 4 {
			w = string([]rune(w)[2:])
		}
		out = append(out, w)
	}
	return out
}

type KBChunk struct {
	ArticleID string  `json:"article_id"`
	Title     string  `json:"title"`
	URL       string  `json:"url"`
	Text      string  `json:"text"`
	Score     float64 `json:"score"`
}

func chunkArticle(body string) []string {
	var chunks []string
	var cur strings.Builder
	for _, para := range strings.Split(body, "\n\n") {
		para = strings.TrimSpace(para)
		if para == "" {
			continue
		}
		if cur.Len() > 0 && (cur.Len()+len(para) > 900 || strings.HasPrefix(para, "#")) {
			chunks = append(chunks, cur.String())
			cur.Reset()
		}
		if cur.Len() > 0 {
			cur.WriteString("\n\n")
		}
		cur.WriteString(para)
	}
	if cur.Len() > 0 {
		chunks = append(chunks, cur.String())
	}
	return chunks
}

// SearchKnowledge ranks published article passages against a query with
// BM25. It runs entirely in-process, so it works with local models and
// needs no embedding service.
func (a *App) SearchKnowledge(ctx context.Context, query, locale string, k int) []KBChunk {
	qterms := tokenize(query)
	if len(qterms) == 0 {
		return nil
	}
	q := `SELECT id, title, slug, locale, body FROM hc_articles WHERE status = 'published' AND ai_source = 1`
	rows, err := a.DB.Q(ctx, q)
	if err != nil {
		return nil
	}
	type doc struct {
		chunk KBChunk
		terms map[string]int
		n     int
		local bool
	}
	var docs []doc
	df := map[string]int{}
	total := 0
	for rows.Next() {
		var id, title, slug, loc, body string
		if rows.Scan(&id, &title, &slug, &loc, &body) != nil {
			continue
		}
		for _, ch := range chunkArticle(body) {
			text := title + "\n" + ch
			toks := tokenize(text)
			tf := map[string]int{}
			for _, t := range toks {
				tf[t]++
			}
			for _, t := range tokenize(title) { // titles count double
				tf[t]++
			}
			for t := range tf {
				df[t]++
			}
			docs = append(docs, doc{
				chunk: KBChunk{ArticleID: id, Title: title, URL: a.PublicURL() + "/help/" + loc + "/articles/" + slug, Text: ch},
				terms: tf, n: len(toks), local: loc == locale,
			})
			total += len(toks)
		}
	}
	rows.Close()
	if len(docs) == 0 {
		return nil
	}
	avg := float64(total) / float64(len(docs))
	const k1, b = 1.4, 0.75
	for i := range docs {
		var s float64
		for _, t := range qterms {
			f := float64(docs[i].terms[t])
			if f == 0 {
				// Cheap prefix match helps with plurals and inflections.
				for term, c := range docs[i].terms {
					if len(t) > 3 && strings.HasPrefix(term, t) {
						f += float64(c) * 0.6
					}
				}
				if f == 0 {
					continue
				}
			}
			idf := math.Log(1 + (float64(len(docs))-float64(df[t])+0.5)/(float64(df[t])+0.5))
			s += idf * (f * (k1 + 1)) / (f + k1*(1-b+b*float64(docs[i].n)/avg))
		}
		if docs[i].local && s > 0 {
			s *= 1.15
		}
		docs[i].chunk.Score = s
	}
	sort.Slice(docs, func(i, j int) bool { return docs[i].chunk.Score > docs[j].chunk.Score })
	if k <= 0 {
		k = 4
	}
	var out []KBChunk
	for _, d := range docs {
		if d.chunk.Score <= 0.2 || len(out) >= k {
			break
		}
		out = append(out, d.chunk)
	}
	return out
}

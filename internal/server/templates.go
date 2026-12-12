package server

import (
	"embed"
	"html/template"
	"net/http"
	"strings"
	"time"

	"github.com/aijacob/hollr/internal/core"
)

//go:embed templates/*.html
var tplFS embed.FS

type templates struct {
	t map[string]*template.Template
}

var helpStrings = map[string]map[string]string{
	"en": {
		"help": "Help center", "search": "Search articles", "search_btn": "Search", "collections": "Browse by topic",
		"popular": "Popular articles", "articles": "articles", "results_for": "Results for", "no_results": "No articles match that search.",
		"helpful": "Was this helpful?", "yes": "Yes", "no": "No", "thanks": "Thanks for the feedback.", "related": "More in this topic",
		"contact": "Still stuck?", "contact_body": "Our team is happy to help.", "portal": "Your conversations", "updated": "Updated",
		"csat_title": "How did we do?", "csat_sub": "Rate your conversation", "csat_comment": "Anything you'd like to add? (optional)",
		"csat_send": "Send rating", "csat_thanks": "Thank you! Your rating helps us get better.", "home": "Home", "back": "Back",
		"empty": "No articles here yet.", "translations": "Also in",
	},
	"ar": {
		"help": "مركز المساعدة", "search": "ابحث في المقالات", "search_btn": "بحث", "collections": "تصفح حسب الموضوع",
		"popular": "المقالات الأكثر قراءة", "articles": "مقالات", "results_for": "نتائج البحث عن", "no_results": "لا توجد مقالات مطابقة.",
		"helpful": "هل كانت هذه المقالة مفيدة؟", "yes": "نعم", "no": "لا", "thanks": "شكراً على ملاحظتك.", "related": "المزيد في هذا الموضوع",
		"contact": "ما زلت بحاجة لمساعدة؟", "contact_body": "فريقنا جاهز لمساعدتك.", "portal": "محادثاتك", "updated": "آخر تحديث",
		"csat_title": "كيف كانت تجربتك؟", "csat_sub": "قيّم المحادثة", "csat_comment": "هل تود إضافة شيء؟ (اختياري)",
		"csat_send": "إرسال التقييم", "csat_thanks": "شكراً لك! تقييمك يساعدنا على التحسن.", "home": "الرئيسية", "back": "رجوع",
		"empty": "لا توجد مقالات هنا بعد.", "translations": "متوفر أيضاً بـ",
	},
}

var langLabel = map[string]string{"en": "English", "ar": "العربية"}

func loadTemplates() *templates {
	funcs := template.FuncMap{
		"html": func(s string) template.HTML { return template.HTML(s) }, // only used for server-rendered Markdown
		"date": func(ms int64) string { return time.UnixMilli(ms).Format("2 Jan 2006") },
		"lang": func(code string) string {
			if l, ok := langLabel[code]; ok {
				return l
			}
			return strings.ToUpper(code)
		},
		"seq": func(n int) []int {
			out := make([]int, n)
			for i := range out {
				out[i] = i + 1
			}
			return out
		},
	}
	base := template.Must(template.New("").Funcs(funcs).ParseFS(tplFS, "templates/layout.html"))
	pages := []string{"help_home", "help_collection", "help_article", "help_search", "csat", "status"}
	t := &templates{t: map[string]*template.Template{}}
	for _, p := range pages {
		c := template.Must(base.Clone())
		t.t[p] = template.Must(c.ParseFS(tplFS, "templates/"+p+".html"))
	}
	return t
}

func (s *Server) pageData(locale string, g core.General, extra map[string]any) map[string]any {
	strs, ok := helpStrings[locale]
	if !ok {
		strs = helpStrings["en"]
	}
	dir := "ltr"
	if strings.HasPrefix(locale, "ar") || locale == "fa" || locale == "ur" {
		dir = "rtl"
	}
	data := map[string]any{"Workspace": g.Name, "Accent": g.Accent, "Logo": g.Logo, "Locale": locale, "Dir": dir, "T": strs,
		"Year": time.Now().Year(), "Other": otherLocale(locale)}
	for k, v := range extra {
		data[k] = v
	}
	return data
}

func otherLocale(l string) string {
	if l == "ar" {
		return "en"
	}
	return "ar"
}

func (s *Server) render(w http.ResponseWriter, name string, data map[string]any) {
	t, ok := s.tpl.t[name]
	if !ok {
		http.Error(w, "template missing", 500)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := t.ExecuteTemplate(w, "layout", data); err != nil {
		s.log.Error("render", "template", name, "err", err)
	}
}

func (s *Server) renderStatus(w http.ResponseWriter, r *http.Request, code int, msg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	s.render(w, "status", s.pageData("en", s.app.General(), map[string]any{"Message": msg}))
}

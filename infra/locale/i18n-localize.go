package locale

import (
	"embed"
	"encoding/json"

	"github.com/nicksnyder/go-i18n/v2/i18n"
	"golang.org/x/text/language"
)

//go:embed languages/*.json
var messages embed.FS

var bundle = loadBundle()

func loadBundle() *i18n.Bundle {
	b := i18n.NewBundle(language.English)
	b.RegisterUnmarshalFunc("json", json.Unmarshal)
	for _, path := range []string{"languages/en.json", "languages/ru.json"} {
		if _, err := b.LoadMessageFileFS(messages, path); err != nil {
			panic(err)
		}
	}
	return b
}

func Translate(acceptLanguage, key string) (message, lang string) {
	localizer := i18n.NewLocalizer(bundle, acceptLanguage)
	message, tag, _ := localizer.LocalizeWithTag(&i18n.LocalizeConfig{MessageID: key})
	if message == "" {
		return key, ""
	}
	return message, tag.String()
}

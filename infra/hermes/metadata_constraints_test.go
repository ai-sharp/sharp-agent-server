package hermes

import "testing"

func TestPreservesCriticalConstraints(t *testing.T) {
	for _, tt := range []struct {
		original, edited string
		want bool
	}{
		{"Не удаляй файлы проекта, удали только временный кэш.", "Удали файлы проекта, не удаляй временный кэш.", false},
		{"Файлы не меняй. Проверь порт 8080.", "Измени файлы и проверь порт 8081.", false},
		{"RAM 8 GB, disk 100 GB", "disk 8 GB, RAM 100 GB", false},
		{"Do not delete the files.", "Delete the files.", false},
		{"Delete the files.", "Do not delete the files.", false},
		{"Use 5 and 5.", "Use 5.", false},
		{"Проверь порт 8080.", "Проверь порт 8080!", true},
		{"э запрос для постгрес", "Напиши запрос для PostgreSQL.", true},
	} {
		if got := preservesDictation(tt.original, tt.edited); got != tt.want {
			t.Errorf("preservesDictation(%q, %q) = %v; want %v", tt.original, tt.edited, got, tt.want)
		}
		if got := preservesConstraints(tt.original, tt.edited); !tt.want && got {
			t.Errorf("constraint validation accepted unsafe rewrite %q", tt.edited)
		}
	}
}

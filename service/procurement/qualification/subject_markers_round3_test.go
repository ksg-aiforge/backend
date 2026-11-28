package qualification

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// Round 3: software the critic found in lot text of any place, descriptions included.
func TestSubjectMarkersRoundThreeSoftwareInAnyPlace(t *testing.T) {
	for _, line := range []string{
		"Учетная запись пользователя", "Пользователи идентификации", "Реестр пользователей",
		"Личный кабинет пользователя", "Аутентификация пользователей",
		"Размещение на хосте", "Виртуальные хосты", "Распознавание лиц", "Роботизация процессов",
		"Голосовой робот", "Программный робот", "Анализ уязвимостей", "Виртуализация рабочих мест",
		"Геоинформационная система", "Интеграция с мессенджерами", "Система поддержки принятия решений",
		"Цифровой двойник предприятия", "Электронная очередь", "Электронный архив", "Электронный дневник",
		"Электронная медицинская карта", "Облако для данных", "Чат-бот для сайта", "Резервное копирование",
		"Видеоаналитика потока", "Средство защиты от НСД",
		// products that are named only in Latin or by a brand
		"MaxPatrol SIEM", "Zabbix", "Moodle", "Trassir", "Revit", "ArcGIS", "Termidesk", "zVirt", "RuBackup",
		"Dallas Lock", "GigaChat",
	} {
		for _, context := range []markerContext{markerInName, markerInDescription} {
			require.True(t, subjectTextMarkerIn(line, context), "%s (context %d)", line, context)
		}
	}
}

// Ordinary words around the new stems stay plain, and so do the look-alikes of the rules.
func TestSubjectMarkersRoundThreeKeepsOrdinaryNames(t *testing.T) {
	for _, line := range append([]string{
		"Шины Континент 225/65", "Удобрение Континент, 50 кг", "Wi-Fi гостевой сети для пользователей", "Гостевая сеть с функцией идентификации пользователей",
		"Доступ в помещение", "Электронная площадка", "Рабочее место", "Портал доступа", "Количество узлов",
		"Покрытие anti-scratch", "Python Oil 5W-40", "Масло Python Oil",
	}, everydaySubjectNames...) {
		require.False(t, subjectTextMarkerIn(line, markerInDescription), line)
	}
	for _, line := range append([]string{"Шины Континент 225/65", "Удобрение Континент, 50 кг"}, everydaySubjectNames...) {
		require.False(t, subjectTextMarkerIn(line, markerInName), line)
	}
}

// Python and Scratch are software only next to a sign of IT.
func TestSubjectMarkersRoundThreePythonAndScratchNeedContext(t *testing.T) {
	for _, line := range []string{"Python 3.11", "Курс Python", "Разработка на Python", "Среда Scratch", "Scratch Junior"} {
		require.True(t, subjectTextMarkerIn(line, markerInDescription), line)
	}
}

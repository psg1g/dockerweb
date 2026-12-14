// Файл parse.go — структуры данных (контейнер, образ, том, статистика) и разбор
// вывода docker. Команда запускается с флагом --format '{{json .}}', поэтому
// каждая строка вывода — отдельный JSON, который здесь превращается в структуру.
package docker

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// Container — контейнер в виде, удобном для интерфейса.
type Container struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Image     string `json:"image"`
	Command   string `json:"command"`
	CreatedAt string `json:"createdAt"`
	Status    string `json:"status"` // человекочитаемый: "Up 2 hours"
	State     string `json:"state"`  // running, exited, paused, restarting, created, dead
	Ports     string `json:"ports"`
	Mounts    string `json:"mounts"`
	Networks  string `json:"networks"`
}

// Image — образ.
type Image struct {
	ID         string `json:"id"`
	Repository string `json:"repository"`
	Tag        string `json:"tag"`
	CreatedAt  string `json:"createdAt"`
	Size       string `json:"size"`
}

// ImageSearchResult — один результат поиска образа в реестре (Docker Hub).
type ImageSearchResult struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Stars       int    `json:"stars"`
	Official    bool   `json:"official"`
	Automated   bool   `json:"automated"`
}

// Volume — том.
type Volume struct {
	Name       string   `json:"name"`
	Driver     string   `json:"driver"`
	Mountpoint string   `json:"mountpoint"`
	Scope      string   `json:"scope"`
	UsedBy     []string `json:"usedBy"`
}

// Stats — нагрузка контейнера.
type Stats struct {
	CPU      string `json:"cpu"`
	MemUsage string `json:"memUsage"`
	MemPerc  string `json:"memPerc"`
	NetIO    string `json:"netIO"`
	BlockIO  string `json:"blockIO"`
	PIDs     string `json:"pids"`
}

// DiskUsage — строка docker system df.
type DiskUsage struct {
	Type        string `json:"type"`
	Total       string `json:"total"`
	Active      string `json:"active"`
	Size        string `json:"size"`
	Reclaimable string `json:"reclaimable"`
}

// Overview — сводка по серверу.
type Overview struct {
	ServerVersion     string      `json:"serverVersion"`
	Name              string      `json:"name"`
	OS                string      `json:"os"`
	Kernel            string      `json:"kernel"`
	CPUs              int         `json:"cpus"`
	MemTotal          int64       `json:"memTotal"`
	Containers        int         `json:"containers"`
	ContainersRunning int         `json:"containersRunning"`
	ContainersPaused  int         `json:"containersPaused"`
	ContainersStopped int         `json:"containersStopped"`
	Images            int         `json:"images"`
	Disk              []DiskUsage `json:"disk"`
}

// parseContainers — превращает вывод «docker ps --format json» (по одному JSON-объекту в строке) в список контейнеров; строки-предупреждения пропускаются.
func parseContainers(out string) ([]Container, error) {
	list := []Container{}
	for _, line := range trimLines(out) {
		if !strings.HasPrefix(line, "{") { // предупреждения docker и прочий шум
			continue
		}
		var r struct{ ID, Names, Image, Command, CreatedAt, Status, State, Ports, Mounts, Networks string }
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			return nil, fmt.Errorf("не удалось разобрать вывод docker: %w", err)
		}
		list = append(list, containerFromRaw(r.ID, r.Names, r.Image, r.Command, r.CreatedAt, r.Status, r.State, r.Ports, r.Mounts, r.Networks))
	}
	return list, nil
}

// containerFromRaw — собирает Container из «сырых» строковых полей docker: берёт первое имя из списка и убирает кавычки у команды.
func containerFromRaw(id, names, image, command, created, status, state, ports, mounts, networks string) Container {
	name := names
	if i := strings.Index(names, ","); i >= 0 {
		name = names[:i]
	}
	return Container{
		ID: id, Name: name, Image: image, Command: strings.Trim(command, `"`), CreatedAt: created,
		Status: status, State: state, Ports: ports, Mounts: mounts, Networks: networks,
	}
}

// parseImages — разбирает вывод «docker images --format json» в список образов.
func parseImages(out string) ([]Image, error) {
	list := []Image{}
	for _, line := range trimLines(out) {
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var r struct{ ID, Repository, Tag, CreatedAt, Size string }
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			return nil, fmt.Errorf("не удалось разобрать вывод docker: %w", err)
		}
		list = append(list, Image{ID: r.ID, Repository: r.Repository, Tag: r.Tag, CreatedAt: r.CreatedAt, Size: r.Size})
	}
	return list, nil
}

// parseVolumes — разбирает вывод «docker volume ls --format json» в список томов.
func parseVolumes(out string) ([]Volume, error) {
	list := []Volume{}
	for _, line := range trimLines(out) {
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var r struct{ Name, Driver, Mountpoint, Scope string }
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			return nil, fmt.Errorf("не удалось разобрать вывод docker: %w", err)
		}
		list = append(list, Volume{Name: r.Name, Driver: r.Driver, Mountpoint: r.Mountpoint, Scope: r.Scope, UsedBy: []string{}})
	}
	return list, nil
}

// parseVolumeUsage разбирает строки "имя_контейнера|том1,том2" (вывод ps --format
// '{{.Names}}|{{.Mounts}}') в карту «том → список контейнеров».
func parseVolumeUsage(out string) map[string][]string {
	usage := map[string][]string{}
	for _, line := range trimLines(out) {
		name, mounts, ok := strings.Cut(line, "|")
		if !ok {
			continue
		}
		for _, m := range strings.Split(mounts, ",") {
			if m = strings.TrimSpace(m); m != "" {
				usage[m] = append(usage[m], name)
			}
		}
	}
	return usage
}

// parseStats — разбирает одну строку «docker stats --no-stream»: загрузка процессора, память, сеть и диск контейнера.
func parseStats(out string) (*Stats, error) {
	for _, line := range trimLines(out) {
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var r struct{ CPUPerc, MemUsage, MemPerc, NetIO, BlockIO, PIDs string }
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			return nil, fmt.Errorf("не удалось разобрать вывод docker: %w", err)
		}
		return &Stats{CPU: r.CPUPerc, MemUsage: r.MemUsage, MemPerc: r.MemPerc, NetIO: r.NetIO, BlockIO: r.BlockIO, PIDs: r.PIDs}, nil
	}
	return nil, fmt.Errorf("docker не вернул статистику (контейнер не запущен?)")
}

// parseInfo — разбирает «docker info --format json»: версию Docker, сведения о сервере и число контейнеров по состояниям.
func parseInfo(out string) (*Overview, error) {
	var r struct {
		ServerVersion     string
		Name              string
		OperatingSystem   string
		KernelVersion     string
		NCPU              int
		MemTotal          int64
		Containers        int
		ContainersRunning int
		ContainersPaused  int
		ContainersStopped int
		Images            int
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &r); err != nil {
		return nil, fmt.Errorf("не удалось разобрать docker info: %w", err)
	}
	return &Overview{
		ServerVersion: r.ServerVersion, Name: r.Name, OS: r.OperatingSystem, Kernel: r.KernelVersion,
		CPUs: r.NCPU, MemTotal: r.MemTotal, Containers: r.Containers, ContainersRunning: r.ContainersRunning,
		ContainersPaused: r.ContainersPaused, ContainersStopped: r.ContainersStopped, Images: r.Images,
		Disk: []DiskUsage{},
	}, nil
}

// parseDF — разбирает «docker system df»: сколько места занимают образы, контейнеры, тома и кэш; строки, которые не удалось разобрать, пропускаются.
func parseDF(out string) []DiskUsage {
	list := []DiskUsage{}
	for _, line := range trimLines(out) {
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var r struct{ Type, TotalCount, Active, Size, Reclaimable string }
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			continue
		}
		list = append(list, DiskUsage{Type: r.Type, Total: r.TotalCount, Active: r.Active, Size: r.Size, Reclaimable: r.Reclaimable})
	}
	return list
}

// firstJSONElement достаёт первый элемент JSON-массива (результат docker inspect).
func firstJSONElement(out string) ([]byte, error) {
	var arr []json.RawMessage
	if err := json.Unmarshal([]byte(out), &arr); err != nil || len(arr) == 0 {
		return nil, fmt.Errorf("docker inspect вернул неожиданный ответ")
	}
	return arr[0], nil
}

// parseImageSearch разбирает вывод `docker search --format '{{json .}}'`.
// В разных версиях Docker числа и признаки приходят то числом/bool, то строкой
// ("123", "[OK]"), поэтому поля читаются как any и приводятся вручную.
func parseImageSearch(out string) ([]ImageSearchResult, error) {
	list := []ImageSearchResult{}
	for _, line := range trimLines(out) {
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var r struct {
			Name, Description                  string
			StarCount, IsOfficial, IsAutomated any
		}
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			return nil, fmt.Errorf("не удалось разобрать вывод docker: %w", err)
		}
		list = append(list, ImageSearchResult{
			Name: r.Name, Description: r.Description,
			Stars: toInt(r.StarCount), Official: toFlag(r.IsOfficial), Automated: toFlag(r.IsAutomated),
		})
	}
	return list, nil
}

// toInt приводит число или строку с числом к int (иначе 0).
func toInt(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(x))
		return n
	}
	return 0
}

// toFlag приводит bool или строку ("[OK]", "true") к bool.
func toFlag(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		x = strings.ToLower(strings.TrimSpace(x))
		return x == "[ok]" || x == "true"
	}
	return false
}

package dashboard

import (
	"dst-management-platform-api/cache"
	"dst-management-platform-api/constant"
	"dst-management-platform-api/database/dao"
	"dst-management-platform-api/database/models"
	"dst-management-platform-api/dst"
	"dst-management-platform-api/logger"
	"dst-management-platform-api/scheduler"
	"dst-management-platform-api/service"
	"dst-management-platform-api/utils"
	"fmt"
	"strconv"
	"strings"
)

// Service 面板模块业务实现，不依赖 gin
type Service struct {
	userDao          *dao.UserDAO
	roomDao          *dao.RoomDAO
	roomSettingDao   *dao.RoomSettingDAO
	globalSettingDao *dao.GlobalSettingDAO
}

// New 创建面板模块 service
func New(userDao *dao.UserDAO, roomDao *dao.RoomDAO, roomSettingDao *dao.RoomSettingDAO, globalSettingDao *dao.GlobalSettingDAO) *Service {
	return &Service{
		userDao:          userDao,
		roomDao:          roomDao,
		roomSettingDao:   roomSettingDao,
		globalSettingDao: globalSettingDao,
	}
}

// hasPermission 判断当前用户是否有房间权限
func (s *Service) hasPermission(actor service.Actor, roomID string) bool {
	// 管理员直接返回true
	if actor.IsAdmin() {
		return true
	}

	dbUser, err := s.userDao.GetUserByUsername(actor.Username)
	if err != nil {
		logger.Logger.Error("查询数据库失败")
		return false
	}
	roomIDs := strings.Split(dbUser.Rooms, ",")
	for _, id := range roomIDs {
		if id == roomID {
			return true
		}
	}

	return false
}

// GameWorldInfo 世界信息及运行状态
type GameWorldInfo struct {
	*models.World
	Status            bool                  `json:"status"`
	PerformanceStatus dst.PerformanceStatus `json:"performanceStatus"`
}

// InfoBaseData 面板基础信息响应 data
type InfoBaseData struct {
	Room        models.Room         `json:"room"`
	Worlds      []GameWorldInfo     `json:"worlds"`
	RoomSetting models.RoomSetting  `json:"roomSetting"`
	Session     dst.RoomSessionInfo `json:"session"`
	Players     []cache.PlayerInfo  `json:"players"`
}

// InfoBase 面板基础信息
func (s *Service) InfoBase(actor service.Actor, roomID int) service.Result {
	if roomID == 0 {
		return service.Fail(constant.CodeDashboardBadRequest)
	}

	if !s.hasPermission(actor, strconv.Itoa(roomID)) {
		return service.Fail(constant.CodeDashboardNoPermission)
	}

	room, worlds, roomSetting, err := dao.FetchGameInfo(roomID)
	if err != nil {
		logger.Logger.Errorf("获取基本信息失败: %v", err)
		return service.Fail(constant.CodeDashboardDBError)
	}

	game := dst.NewGameController(room, worlds, roomSetting, actor.Lang)

	var gameWorldInfo []GameWorldInfo

	for _, world := range *worlds {
		gameWorldInfo = append(gameWorldInfo, GameWorldInfo{
			World:             &world,
			Status:            game.WorldUpStatus(world.ID),
			PerformanceStatus: game.WorldPerformanceStatus(world.ID),
		})
	}

	cache.PlayersStatisticMutex.Lock()
	defer cache.PlayersStatisticMutex.Unlock()

	var players []cache.PlayerInfo

	if len(cache.PlayersStatistic[roomID]) > 0 {
		players = cache.PlayersStatistic[roomID][len(cache.PlayersStatistic[roomID])-1].PlayerInfo
	} else {
		players = []cache.PlayerInfo{}
	}

	return service.Success(InfoBaseData{
		Room:        *room,
		Worlds:      gameWorldInfo,
		RoomSetting: *roomSetting,
		Session:     *game.SessionInfo(),
		Players:     players,
	})
}

// ContainerInfo 容器（cgroup）视角的系统资源快照，容器内相对限额计算
type ContainerInfo struct {
	CpuPercent       float64 `json:"cpuPercent"`    // % of CPU limit (or of all cores when unlimited)
	CpuLimitCores    float64 `json:"cpuLimitCores"` // 0 = 无上限
	MemoryPercent    float64 `json:"memoryPercent"` // % of memory limit (or of host total when unlimited)
	MemoryUsedBytes  uint64  `json:"memoryUsedBytes"`
	MemoryLimitBytes uint64  `json:"memoryLimitBytes"` // 0 = 无上限
	SwapPercent      float64 `json:"swapPercent"`
	SwapUsedBytes    uint64  `json:"swapUsedBytes"`
	SwapLimitBytes   uint64  `json:"swapLimitBytes"` // 0 = 无上限
}

// RoomProcessWorld 单个世界进程的实时资源（取自世界监控缓存的最新采样）
type RoomProcessWorld struct {
	WorldID    int     `json:"worldID"`
	WorldName  string  `json:"worldName"`
	IsMaster   bool    `json:"isMaster"`
	Running    bool    `json:"running"`
	Cpu        float64 `json:"cpu"`        // % of one core, summed across worlds for the room total
	MemSizeMB  float64 `json:"memSizeMB"`  // RSS
	MemPercent float64 `json:"memPercent"` // 相对容器内存上限（无上限时相对宿主机总内存）
}

// RoomProcessInfo 当前房间全部世界进程的资源汇总（控制面板「系统信息」改按此口径展示）
type RoomProcessInfo struct {
	RoomID     int                `json:"roomID"`
	Running    bool               `json:"running"`
	CpuTotal   float64            `json:"cpuTotal"`
	MemTotalMB float64            `json:"memTotalMB"`
	MemPercent float64            `json:"memPercent"`
	Worlds     []RoomProcessWorld `json:"worlds"`
}

// InfoSysData 系统信息响应 data。Cpu/Memory 为宿主机口径（兼容旧前端）；
// Scope 为检测到的默认视角（容器内为 container，否则 host），Container/Room 为新增明细。
type InfoSysData struct {
	Cpu       float64          `json:"cpu"`
	Memory    float64          `json:"memory"`
	Updating  bool             `json:"updating"`
	Scope     string           `json:"scope"`
	Load1     float64          `json:"load1"`
	Container *ContainerInfo   `json:"container,omitempty"`
	Room      *RoomProcessInfo `json:"room,omitempty"`
}

// InfoSys 系统资源与更新状态。roomID>0 且当前用户有权限时附带该房间的世界进程汇总。
func (s *Service) InfoSys(actor service.Actor, roomID int) service.Result {
	data := InfoSysData{
		Cpu:      utils.CpuUsage(),
		Memory:   utils.MemoryUsage(),
		Updating: cache.GameTask.Busy(),
		Scope:    "host",
	}

	load1, _, _ := utils.LoadAvg()
	data.Load1 = load1

	container := utils.ContainerSampleNow()
	var memDenomBytes uint64
	if container.Available {
		data.Scope = "container"
		data.Container = &ContainerInfo{
			CpuPercent:       container.CpuPercent,
			CpuLimitCores:    container.CpuLimitCores,
			MemoryPercent:    container.MemoryPercent,
			MemoryUsedBytes:  container.MemoryUsedBytes,
			MemoryLimitBytes: container.MemoryLimitBytes,
			SwapPercent:      container.SwapPercent,
			SwapUsedBytes:    container.SwapUsedBytes,
			SwapLimitBytes:   container.SwapLimitBytes,
		}
		memDenomBytes = container.MemoryLimitBytes
	}
	if memDenomBytes == 0 {
		memDenomBytes = utils.HostMemoryTotalBytes()
	}

	if roomID > 0 && s.hasPermission(actor, strconv.Itoa(roomID)) {
		if roomInfo, err := s.roomProcessInfo(roomID, memDenomBytes); err == nil {
			data.Room = roomInfo
		} else {
			logger.Logger.Warnf("获取房间进程信息失败, roomID: %d, err: %v", roomID, err)
		}
	}

	return service.Success(data)
}

// roomProcessInfo 从世界监控缓存（scheduler 每分钟采样）汇总房间进程资源
func (s *Service) roomProcessInfo(roomID int, memDenomBytes uint64) (*RoomProcessInfo, error) {
	_, worlds, _, err := dao.FetchGameInfo(roomID)
	if err != nil {
		return nil, err
	}

	info := &RoomProcessInfo{
		RoomID: roomID,
		Worlds: []RoomProcessWorld{},
	}

	cache.WorldMetricsMutex.RLock()
	defer cache.WorldMetricsMutex.RUnlock()

	for _, world := range *worlds {
		pw := RoomProcessWorld{
			WorldID:   world.ID,
			WorldName: world.WorldName,
			IsMaster:  world.IsMaster,
		}

		// WorldMetricsData.Cpu 为进程 CPU%，MemSize 为 RSS(MB)（见 dst.PerformanceStatus）
		if samples := cache.WorldMetrics[world.ID]; len(samples) > 0 {
			latest := samples[len(samples)-1]
			pw.Cpu = latest.Cpu
			pw.MemSizeMB = latest.MemSize
		}

		pw.Running = pw.Cpu > 0 || pw.MemSizeMB > 0
		if memDenomBytes > 0 && pw.MemSizeMB > 0 {
			pw.MemPercent = pw.MemSizeMB * 1024 * 1024 / float64(memDenomBytes) * 100
		}

		if pw.Running {
			info.Running = true
			info.CpuTotal += pw.Cpu
			info.MemTotalMB += pw.MemSizeMB
			if memDenomBytes > 0 {
				info.MemPercent += pw.MemPercent
			}
		}

		info.Worlds = append(info.Worlds, pw)
	}

	return info, nil
}

// ConnectionCode 生成直连代码
func (s *Service) ConnectionCode(actor service.Actor, roomID int) service.Result {
	if roomID == 0 {
		return service.Fail(constant.CodeDashboardBadRequest)
	}

	if !s.hasPermission(actor, strconv.Itoa(roomID)) {
		return service.Fail(constant.CodeDashboardNoPermission)
	}

	room, worlds, roomSetting, err := dao.FetchGameInfo(roomID)
	if err != nil {
		logger.Logger.Errorf("获取基本信息失败: %v", err)
		return service.Fail(constant.CodeDashboardDBError)
	}

	var connectionCode string

	if roomSetting.CustomIP == "" {
		// 返回默认直连代码
		var (
			internetIp string
			masterPort int
		)

		if cache.InternetIP == "" {
			internetIp, err = scheduler.GetInternetIP1()
			if err != nil {
				logger.Logger.Warnf("调用公网ip接口1失败: %v", err)
				internetIp, err = scheduler.GetInternetIP2()
				if err != nil {
					logger.Logger.Warnf("调用公网ip接口2失败: %v", err)
					return service.Fail(constant.CodeDashboardConnectionCodeFail)
				}
			}
			cache.InternetIP = internetIp
		} else {
			logger.Logger.Debug("发现缓存的公网IP")
			internetIp = cache.InternetIP
		}

		for _, world := range *worlds {
			if world.IsMaster {
				masterPort = world.ServerPort
			}
		}
		if masterPort == 0 {
			masterPort = (*worlds)[0].ServerPort
		}
		if room.Password == "" {
			connectionCode = fmt.Sprintf("c_connect('%s', %d)", internetIp, masterPort)
		} else {
			connectionCode = fmt.Sprintf("c_connect('%s', %d, '%s')", internetIp, masterPort, room.Password)
		}
	} else {
		// 返回自定义直连代码
		if room.Password == "" {
			connectionCode = fmt.Sprintf("c_connect('%s', %d)", roomSetting.CustomIP, roomSetting.CustomPort)
		} else {
			connectionCode = fmt.Sprintf("c_connect('%s', %d, '%s')", roomSetting.CustomIP, roomSetting.CustomPort, room.Password)
		}
	}

	return service.Success(connectionCode)
}

// ConnectionCodeUpdate 保存自定义直连地址
func (s *Service) ConnectionCodeUpdate(actor service.Actor, roomID int, ip string, port int) service.Result {
	if !s.hasPermission(actor, strconv.Itoa(roomID)) {
		return service.Fail(constant.CodeDashboardNoPermission)
	}

	roomSetting, err := s.roomSettingDao.GetRoomSettingsByRoomID(roomID)
	if err != nil {
		logger.Logger.Errorf("获取基本信息失败: %v", err)
		return service.Fail(constant.CodeDashboardDBError)
	}
	roomSetting.CustomIP = ip
	roomSetting.CustomPort = port

	err = s.roomSettingDao.UpdateRoomSetting(roomSetting)
	if err != nil {
		logger.Logger.Errorf("修改房间设置失败, err: %v", err)
		return service.Fail(constant.CodeDashboardUpdateFail)
	}

	return service.Msg("update success", nil)
}

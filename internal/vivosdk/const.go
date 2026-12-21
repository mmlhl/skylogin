// Package vivosdk 实现 vivo 联运渠道的纯协议登录、二次验证、凭证续期与小号切换接口。
package vivosdk

// 服务端域名与固定应用元数据。
const (
	// UsrsysDomain 是 vivo 主账号认证域名。
	UsrsysDomain = "https://usrsys.vivo.com.cn"
	// JointAccountDomain 是 vivo 联运小号接口域名。
	JointAccountDomain = "https://joint-account.vivo.com.cn"
	// JointDomain 是 vivo 联运短信登录接口域名。
	JointDomain = "https://joint.vivo.com.cn"
	// GameVIPDomain 是 vivo 游戏中心用户资料接口域名（获取真实游戏中心昵称）。
	GameVIPDomain = "https://gamevip.vivo.com.cn"

	// PkgName 是光·遇 vivo 渠道包的包名。
	PkgName = "com.netease.sky.vivo"
	// VerCode 是联运安全插件客户端版本号。
	VerCode = "apk_6.9.2.0"
	// VivoUnionAppID 是光·遇在 vivo 联运平台的 AppID。
	VivoUnionAppID = "101281099"

	// signSalt 是请求签名参数 s 使用的 361 字节固定盐值。
	signSalt = "R7cF8SoztcIzrECAIiz%2F0buRl2GGnQF4QJwyuINtTLWSIjNI9TsfuvNQTxiq%2BP0yAVt1ZRSyy5AsSfeNGwoa6AmPkwxjpni6quiOuuID1wZbrrj2PvG9%2B069AZLTu%2Fyr0luWfhhKDPGtYpuk4xBZrHvsbVvgjHGwqY6zIQFFGy6lNVfTvKV%2BMqOVHM8X6Qiphp2ckuQfZd5oqXcQSpUwEC8GnzKSv2XA7QfOG4kdVwxu9WNAUas0fky1Cq%2F%2Bj%2BttR6TRzWwBFMQZEX02LTQn6YyB6LyftWv%2F0YPlU6Hh38scNSTeTaOW1j8vMxdGB6bWg1fZNIq3T7t%2FU3W%2FQyz"
)

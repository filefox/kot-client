package main

import (
	"os"
	"path/filepath"
	"strings"
)

// builtinRuleSeeds provides curated starter rule sets so Clash-Verge-style
// category routing (AI, Streaming, Telegram, GitHub, Apple, China, etc.) works
// immediately out of the box before the user fetches full upstream GitHub lists.
// Clicking "一键拉取 / 更新全部" seamlessly replaces these seeds with the full
// upstream MetaCubeX / blackmatrix7 / Loyalsoldier lists (hundreds of thousands of entries).
var builtinRuleSeeds = map[string]string{
	"reject": strings.TrimSpace(`
DOMAIN-SUFFIX,doubleclick.net
DOMAIN-SUFFIX,googlesyndication.com
DOMAIN-SUFFIX,googleadservices.com
DOMAIN-SUFFIX,adservice.google.com
DOMAIN-SUFFIX,taboola.com
DOMAIN-SUFFIX,outbrain.com
DOMAIN-SUFFIX,criteo.com
DOMAIN-SUFFIX,scorecardresearch.com
DOMAIN-SUFFIX,adnxs.com
DOMAIN-SUFFIX,ads.yahoo.com
DOMAIN-SUFFIX,pos.baidu.com
DOMAIN-SUFFIX,cpro.baidu.com
DOMAIN-SUFFIX,umeng.com
DOMAIN-SUFFIX,umengcloud.com
`) + "\n",

	"private": strings.TrimSpace(`
DOMAIN-SUFFIX,local
DOMAIN-SUFFIX,localhost
DOMAIN-SUFFIX,lan
DOMAIN-SUFFIX,home.arpa
DOMAIN-SUFFIX,internal
DOMAIN-SUFFIX,localdomain
DOMAIN-SUFFIX,router.asus.com
DOMAIN-SUFFIX,msftconnecttest.com
DOMAIN-SUFFIX,msftncsi.com
`) + "\n",

	"lancidr": strings.TrimSpace(`
IP-CIDR,0.0.0.0/8
IP-CIDR,10.0.0.0/8
IP-CIDR,100.64.0.0/10
IP-CIDR,127.0.0.0/8
IP-CIDR,169.254.0.0/16
IP-CIDR,172.16.0.0/12
IP-CIDR,192.168.0.0/16
IP-CIDR,224.0.0.0/4
IP-CIDR,240.0.0.0/4
IP-CIDR6,::1/128
IP-CIDR6,fc00::/7
IP-CIDR6,fe80::/10
`) + "\n",

	"ai": strings.TrimSpace(`
DOMAIN-SUFFIX,openai.com
DOMAIN-SUFFIX,chatgpt.com
DOMAIN-SUFFIX,oaistatic.com
DOMAIN-SUFFIX,oaiusercontent.com
DOMAIN-SUFFIX,auth0.openai.com
DOMAIN-SUFFIX,sora.com
DOMAIN-SUFFIX,anthropic.com
DOMAIN-SUFFIX,claude.ai
DOMAIN-SUFFIX,claude.com
DOMAIN-SUFFIX,claudeusercontent.com
DOMAIN-SUFFIX,gemini.google.com
DOMAIN-SUFFIX,aistudio.google.com
DOMAIN-SUFFIX,generativelanguage.googleapis.com
DOMAIN-SUFFIX,proactivebackend-pa.googleapis.com
DOMAIN-SUFFIX,alkalimakersuite-pa.clients6.google.com
DOMAIN-SUFFIX,ai.google.dev
DOMAIN-SUFFIX,deepmind.com
DOMAIN-SUFFIX,deepmind.google
DOMAIN-SUFFIX,notebooklm.google.com
DOMAIN-SUFFIX,notebooklm.google
DOMAIN-SUFFIX,labs.google
DOMAIN-SUFFIX,jules.google.com
DOMAIN-SUFFIX,antigravity.google
DOMAIN-SUFFIX,perplexity.ai
DOMAIN-SUFFIX,pplx.ai
DOMAIN-SUFFIX,cursor.sh
DOMAIN-SUFFIX,cursor.com
DOMAIN-SUFFIX,cursor-cdn.com
DOMAIN-SUFFIX,codeium.com
DOMAIN-SUFFIX,windsurf.com
DOMAIN-SUFFIX,githubcopilot.com
DOMAIN-SUFFIX,copilot.microsoft.com
DOMAIN-SUFFIX,x.ai
DOMAIN-SUFFIX,grok.com
DOMAIN-SUFFIX,grok.x.ai
DOMAIN-SUFFIX,midjourney.com
DOMAIN-SUFFIX,poe.com
DOMAIN-SUFFIX,mistral.ai
DOMAIN-SUFFIX,groq.com
DOMAIN-SUFFIX,cohere.ai
DOMAIN-SUFFIX,cohere.com
DOMAIN-SUFFIX,huggingface.co
DOMAIN-SUFFIX,hf.co
DOMAIN-SUFFIX,character.ai
DOMAIN-SUFFIX,replicate.com
DOMAIN-SUFFIX,together.ai
DOMAIN-SUFFIX,together.xyz
DOMAIN-SUFFIX,openrouter.ai
DOMAIN-SUFFIX,meta.ai
DOMAIN-SUFFIX,civitai.com
DOMAIN-SUFFIX,dify.ai
DOMAIN-SUFFIX,v0.dev
DOMAIN-SUFFIX,bolt.new
DOMAIN-SUFFIX,lovable.dev
DOMAIN-SUFFIX,manus.im
DOMAIN-SUFFIX,elevenlabs.io
DOMAIN-SUFFIX,suno.ai
DOMAIN-SUFFIX,suno.com
DOMAIN-SUFFIX,runwayml.com
DOMAIN-SUFFIX,klingai.com
DOMAIN-KEYWORD,openai
DOMAIN-KEYWORD,anthropic
`) + "\n",

	"youtube": strings.TrimSpace(`
DOMAIN-SUFFIX,youtube.com
DOMAIN-SUFFIX,youtu.be
DOMAIN-SUFFIX,googlevideo.com
DOMAIN-SUFFIX,ytimg.com
DOMAIN-SUFFIX,yt.be
DOMAIN-SUFFIX,ggpht.com
DOMAIN-SUFFIX,youtubei.googleapis.com
DOMAIN-SUFFIX,youtube-nocookie.com
DOMAIN-SUFFIX,youtubekids.com
DOMAIN-SUFFIX,yt3.ggpht.com
DOMAIN-KEYWORD,youtube
`) + "\n",

	"netflix": strings.TrimSpace(`
DOMAIN-SUFFIX,netflix.com
DOMAIN-SUFFIX,netflix.net
DOMAIN-SUFFIX,nflxext.com
DOMAIN-SUFFIX,nflximg.com
DOMAIN-SUFFIX,nflximg.net
DOMAIN-SUFFIX,nflxso.net
DOMAIN-SUFFIX,nflxvideo.net
DOMAIN-SUFFIX,netflixdnstest0.com
DOMAIN-SUFFIX,netflixdnstest1.com
DOMAIN-SUFFIX,netflixdnstest2.com
DOMAIN-SUFFIX,netflixdnstest3.com
DOMAIN-SUFFIX,netflixdnstest4.com
DOMAIN-SUFFIX,netflixdnstest5.com
DOMAIN-SUFFIX,netflixdnstest6.com
DOMAIN-SUFFIX,netflixdnstest7.com
DOMAIN-SUFFIX,netflixdnstest8.com
DOMAIN-SUFFIX,netflixdnstest9.com
DOMAIN-SUFFIX,fast.com
`) + "\n",

	"disney": strings.TrimSpace(`
DOMAIN-SUFFIX,disneyplus.com
DOMAIN-SUFFIX,disney-plus.net
DOMAIN-SUFFIX,disneystreaming.com
DOMAIN-SUFFIX,dssott.com
DOMAIN-SUFFIX,bamgrid.com
DOMAIN-SUFFIX,bam.nr-data.net
DOMAIN-SUFFIX,disney.com
DOMAIN-SUFFIX,hotstar.com
DOMAIN-SUFFIX,starott.com
DOMAIN-SUFFIX,espn.com
DOMAIN-SUFFIX,espncdn.com
`) + "\n",

	"tiktok": strings.TrimSpace(`
DOMAIN-SUFFIX,tiktok.com
DOMAIN-SUFFIX,tiktokv.com
DOMAIN-SUFFIX,tiktokcdn.com
DOMAIN-SUFFIX,tiktokcdn-us.com
DOMAIN-SUFFIX,tiktokcdn-eu.com
DOMAIN-SUFFIX,musical.ly
DOMAIN-SUFFIX,byteoversea.com
DOMAIN-SUFFIX,ibytedtos.com
DOMAIN-SUFFIX,ipstatp.com
DOMAIN-SUFFIX,muscdn.com
DOMAIN-SUFFIX,sgsnssdk.com
DOMAIN-SUFFIX,tik-tokapi.com
DOMAIN-SUFFIX,ttwstatic.com
`) + "\n",

	"spotify": strings.TrimSpace(`
DOMAIN-SUFFIX,spotify.com
DOMAIN-SUFFIX,scdn.co
DOMAIN-SUFFIX,spotifycdn.com
DOMAIN-SUFFIX,spotifycdn.net
DOMAIN-SUFFIX,spoti.fi
DOMAIN-SUFFIX,pscdn.co
DOMAIN-SUFFIX,spotify.design
DOMAIN-KEYWORD,spotify
`) + "\n",

	"streaming": strings.TrimSpace(`
DOMAIN-SUFFIX,hbo.com
DOMAIN-SUFFIX,hbomax.com
DOMAIN-SUFFIX,max.com
DOMAIN-SUFFIX,hulu.com
DOMAIN-SUFFIX,huluim.com
DOMAIN-SUFFIX,primevideo.com
DOMAIN-SUFFIX,aiv-cdn.net
DOMAIN-SUFFIX,aiv-delivery.net
DOMAIN-SUFFIX,pv-cdn.net
DOMAIN-SUFFIX,twitch.tv
DOMAIN-SUFFIX,ttvnw.net
DOMAIN-SUFFIX,jtvnw.net
DOMAIN-SUFFIX,bahamut.com.tw
DOMAIN-SUFFIX,gamer.com.tw
DOMAIN-SUFFIX,crunchyroll.com
DOMAIN-SUFFIX,vrv.co
DOMAIN-SUFFIX,bbc.co.uk
DOMAIN-SUFFIX,bbci.co.uk
DOMAIN-SUFFIX,vimeo.com
DOMAIN-SUFFIX,vimeocdn.com
DOMAIN-SUFFIX,dailymotion.com
DOMAIN-SUFFIX,paramountplus.com
DOMAIN-SUFFIX,peacocktv.com
DOMAIN-SUFFIX,dazn.com
DOMAIN-SUFFIX,soundcloud.com
DOMAIN-SUFFIX,sndcdn.com
DOMAIN-SUFFIX,abema.tv
DOMAIN-SUFFIX,abema.io
DOMAIN-SUFFIX,nicovideo.jp
DOMAIN-SUFFIX,nimg.jp
DOMAIN-SUFFIX,viu.com
DOMAIN-SUFFIX,viu.tv
DOMAIN-SUFFIX,mytvsuper.com
DOMAIN-SUFFIX,tvb.com
DOMAIN-SUFFIX,kktv.me
DOMAIN-SUFFIX,linetv.tw
DOMAIN-SUFFIX,iq.com
`) + "\n",

	"telegram": strings.TrimSpace(`
DOMAIN-SUFFIX,t.me
DOMAIN-SUFFIX,tdesktop.com
DOMAIN-SUFFIX,telegra.ph
DOMAIN-SUFFIX,telegram.me
DOMAIN-SUFFIX,telegram.org
DOMAIN-SUFFIX,telegram.dog
DOMAIN-SUFFIX,telegram.space
DOMAIN-SUFFIX,telesco.pe
DOMAIN-SUFFIX,tx.me
DOMAIN-SUFFIX,cdn-telegram.org
DOMAIN-SUFFIX,fragment.com
IP-CIDR,91.105.192.0/23
IP-CIDR,91.108.4.0/22
IP-CIDR,91.108.8.0/22
IP-CIDR,91.108.12.0/22
IP-CIDR,91.108.16.0/22
IP-CIDR,91.108.20.0/22
IP-CIDR,91.108.56.0/22
IP-CIDR,149.154.160.0/20
IP-CIDR,185.76.151.0/24
IP-CIDR6,2001:67c:4e8::/48
IP-CIDR6,2001:b28:f23c::/48
IP-CIDR6,2001:b28:f23d::/48
IP-CIDR6,2001:b28:f23f::/48
IP-CIDR6,2a0a:f280::/32
`) + "\n",

	"github": strings.TrimSpace(`
DOMAIN-SUFFIX,github.com
DOMAIN-SUFFIX,github.io
DOMAIN-SUFFIX,github.dev
DOMAIN-SUFFIX,github.blog
DOMAIN-SUFFIX,githubassets.com
DOMAIN-SUFFIX,githubusercontent.com
DOMAIN-SUFFIX,ghcr.io
DOMAIN-SUFFIX,git.io
DOMAIN-SUFFIX,githubapp.com
DOMAIN-SUFFIX,githubstatus.com
DOMAIN-SUFFIX,dependabot.com
DOMAIN-SUFFIX,npmjs.org
DOMAIN-SUFFIX,npmjs.com
`) + "\n",

	"google": strings.TrimSpace(`
DOMAIN-SUFFIX,google.com
DOMAIN-SUFFIX,google.com.hk
DOMAIN-SUFFIX,google.co.jp
DOMAIN-SUFFIX,google.co.uk
DOMAIN-SUFFIX,googleapis.com
DOMAIN-SUFFIX,gstatic.com
DOMAIN-SUFFIX,googleusercontent.com
DOMAIN-SUFFIX,gmail.com
DOMAIN-SUFFIX,gvt1.com
DOMAIN-SUFFIX,gvt2.com
DOMAIN-SUFFIX,gvt3.com
DOMAIN-SUFFIX,android.com
DOMAIN-SUFFIX,chromium.org
DOMAIN-SUFFIX,chrome.com
DOMAIN-SUFFIX,firebaseio.com
DOMAIN-SUFFIX,firebaseapp.com
DOMAIN-SUFFIX,appspot.com
DOMAIN-SUFFIX,blogger.com
DOMAIN-SUFFIX,g.co
DOMAIN-SUFFIX,goo.gl
DOMAIN-SUFFIX,googleblog.com
DOMAIN-SUFFIX,googlesource.com
DOMAIN-SUFFIX,golang.org
DOMAIN-SUFFIX,go.dev
DOMAIN-SUFFIX,pkg.go.dev
DOMAIN-SUFFIX,withgoogle.com
DOMAIN-SUFFIX,recaptcha.net
`) + "\n",

	"microsoft": strings.TrimSpace(`
DOMAIN-SUFFIX,microsoft.com
DOMAIN-SUFFIX,live.com
DOMAIN-SUFFIX,office.com
DOMAIN-SUFFIX,office365.com
DOMAIN-SUFFIX,office.net
DOMAIN-SUFFIX,onedrive.com
DOMAIN-SUFFIX,1drv.com
DOMAIN-SUFFIX,1drv.ms
DOMAIN-SUFFIX,sharepoint.com
DOMAIN-SUFFIX,azure.com
DOMAIN-SUFFIX,azureedge.net
DOMAIN-SUFFIX,bing.com
DOMAIN-SUFFIX,msn.com
DOMAIN-SUFFIX,visualstudio.com
DOMAIN-SUFFIX,vscode.dev
DOMAIN-SUFFIX,vsassets.io
DOMAIN-SUFFIX,xbox.com
DOMAIN-SUFFIX,xboxlive.com
DOMAIN-SUFFIX,skype.com
DOMAIN-SUFFIX,windows.com
DOMAIN-SUFFIX,windowsupdate.com
`) + "\n",

	"apple": strings.TrimSpace(`
DOMAIN-SUFFIX,apple.com
DOMAIN-SUFFIX,icloud.com
DOMAIN-SUFFIX,icloud-content.com
DOMAIN-SUFFIX,mzstatic.com
DOMAIN-SUFFIX,cdn-apple.com
DOMAIN-SUFFIX,itunes.com
DOMAIN-SUFFIX,apple-dns.net
DOMAIN-SUFFIX,aaplimg.com
DOMAIN-SUFFIX,me.com
DOMAIN-SUFFIX,apple.news
DOMAIN-SUFFIX,apple.co
DOMAIN-SUFFIX,appstore.com
`) + "\n",

	"bilibili": strings.TrimSpace(`
DOMAIN-SUFFIX,bilibili.com
DOMAIN-SUFFIX,bilibili.tv
DOMAIN-SUFFIX,biliapi.net
DOMAIN-SUFFIX,biliapi.com
DOMAIN-SUFFIX,hdslb.com
DOMAIN-SUFFIX,acgvideo.com
DOMAIN-SUFFIX,b23.tv
DOMAIN-SUFFIX,bilivideo.com
DOMAIN-SUFFIX,bilivideo.cn
DOMAIN-SUFFIX,biligame.com
DOMAIN-SUFFIX,biligame.net
`) + "\n",

	"geoip-telegram": strings.TrimSpace(`
IP-CIDR,91.105.192.0/23
IP-CIDR,91.108.4.0/22
IP-CIDR,91.108.8.0/22
IP-CIDR,91.108.12.0/22
IP-CIDR,91.108.16.0/22
IP-CIDR,91.108.20.0/22
IP-CIDR,91.108.56.0/22
IP-CIDR,149.154.160.0/20
IP-CIDR,185.76.151.0/24
IP-CIDR6,2001:67c:4e8::/48
IP-CIDR6,2001:b28:f23c::/48
IP-CIDR6,2001:b28:f23d::/48
IP-CIDR6,2001:b28:f23f::/48
IP-CIDR6,2a0a:f280::/32
`) + "\n",

	"geoip-netflix": strings.TrimSpace(`
IP-CIDR,23.246.0.0/18
IP-CIDR,37.77.184.0/21
IP-CIDR,45.57.0.0/17
IP-CIDR,64.120.128.0/17
IP-CIDR,66.197.128.0/17
IP-CIDR,108.175.32.0/20
IP-CIDR,192.173.64.0/18
IP-CIDR,198.38.96.0/19
IP-CIDR,198.45.48.0/20
`) + "\n",

	"geoip-cloudflare": strings.TrimSpace(`
IP-CIDR,104.16.0.0/13
IP-CIDR,104.24.0.0/14
IP-CIDR,172.64.0.0/13
IP-CIDR,162.158.0.0/15
IP-CIDR,188.114.96.0/20
IP-CIDR,198.41.128.0/17
`) + "\n",

	"direct": strings.TrimSpace(`
DOMAIN-SUFFIX,cn
DOMAIN-SUFFIX,baidu.com
DOMAIN-SUFFIX,bdimg.com
DOMAIN-SUFFIX,bdstatic.com
DOMAIN-SUFFIX,qq.com
DOMAIN-SUFFIX,gtimg.com
DOMAIN-SUFFIX,qpic.cn
DOMAIN-SUFFIX,weixin.com
DOMAIN-SUFFIX,wechat.com
DOMAIN-SUFFIX,alipay.com
DOMAIN-SUFFIX,alipayobjects.com
DOMAIN-SUFFIX,taobao.com
DOMAIN-SUFFIX,tmall.com
DOMAIN-SUFFIX,alicdn.com
DOMAIN-SUFFIX,aliyun.com
DOMAIN-SUFFIX,jd.com
DOMAIN-SUFFIX,360buyimg.com
DOMAIN-SUFFIX,163.com
DOMAIN-SUFFIX,126.com
DOMAIN-SUFFIX,netease.com
DOMAIN-SUFFIX,zhihu.com
DOMAIN-SUFFIX,zhimg.com
DOMAIN-SUFFIX,weibo.com
DOMAIN-SUFFIX,douyin.com
DOMAIN-SUFFIX,bytedance.com
DOMAIN-SUFFIX,toutiao.com
DOMAIN-SUFFIX,meituan.com
DOMAIN-SUFFIX,dianping.com
DOMAIN-SUFFIX,xiaomi.com
DOMAIN-SUFFIX,mi.com
DOMAIN-SUFFIX,huawei.com
DOMAIN-SUFFIX,csdn.net
DOMAIN-SUFFIX,gitee.com
DOMAIN-SUFFIX,feishu.cn
DOMAIN-SUFFIX,dingtalk.com
DOMAIN-SUFFIX,wps.cn
DOMAIN-SUFFIX,12306.cn
`) + "\n",
}

func countSeedLines(content string) int {
	n := 0
	for _, l := range strings.Split(content, "\n") {
		l = strings.TrimSpace(l)
		if l != "" && !strings.HasPrefix(l, "#") {
			n++
		}
	}
	return n
}

// ensureSeededRuleSets materializes missing built-in starter .list files into
// <dataDir>/rulesets/ so category routing works immediately without waiting for
// an initial GitHub download. Already-downloaded upstream files are never overwritten.
func ensureSeededRuleSets(dataDir string, subs []RuleSubscription) bool {
	if strings.TrimSpace(dataDir) == "" {
		return false
	}
	dir := rulesetsDir(dataDir)
	changed := false
	for i := range subs {
		tag := sanitizeRuleTag(subs[i].Tag)
		seed, ok := builtinRuleSeeds[tag]
		if !ok {
			continue
		}
		p := filepath.Join(dir, tag+".list")
		if fi, err := os.Stat(p); err == nil && fi.Size() > 0 {
			continue
		}
		if _, err := writeCompiledRuleSet(dataDir, tag, seed); err != nil {
			continue
		}
		if subs[i].EntryCount == 0 {
			subs[i].EntryCount = countSeedLines(seed)
		}
		if subs[i].LastUpdated == "" {
			subs[i].LastUpdated = "内置精简库"
		}
		changed = true
	}
	return changed
}

import React from 'react';
import { ConfigProvider, theme as antdTheme } from 'antd';
import './App.css';
import { Routes, Route } from 'react-router-dom';
import RootLayout from './component/layout/index';
import LiveList from './component/live-list/index';
import LiveInfo from './component/live-info/index';
import ConfigInfo from './component/config-info/index';
import FileList from './component/file-list/index';
import TaskPage from './component/task-page/index';
import IOStats from './component/io-stats/index';
import UpdateBanner from './component/update-banner/index';
import FFmpegBanner from './component/ffmpeg-banner/index';
import UpdatePage from './component/update-page/index';
import DanmakuSettings from './component/danmaku-config/index';
import { useThemeMode } from './utils/theme';

const App: React.FC = () => {
  const { effective, isSystemDefault, toggle } = useThemeMode();

  return (
    <ConfigProvider
      theme={{
        algorithm: effective === 'dark' ? antdTheme.darkAlgorithm : antdTheme.defaultAlgorithm,
      }}
    >
      <FFmpegBanner />
      <UpdateBanner />
      <RootLayout colorScheme={effective} isSystemDefault={isSystemDefault} onToggleTheme={toggle}>
        <Routes>
          <Route path="/update/*" element={<UpdatePage />} />
          <Route path="/iostats/*" element={<IOStats />} />
          <Route path="/tasks/*" element={<TaskPage />} />
          <Route path="/fileList/*" element={<FileList />} />
          <Route path="/danmaku" element={<DanmakuSettings />} />
          <Route path="/configInfo/*" element={<ConfigInfo />} />
          <Route path="/liveInfo" element={<LiveInfo />} />
          <Route path="/" element={<LiveList />} />
        </Routes>
      </RootLayout>
    </ConfigProvider>
  );
}

export default App;



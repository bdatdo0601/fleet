plugins {
  alias(libs.plugins.android.application)
}

android {
  namespace = "com.fleet.charm.watchface"
  compileSdk = 36

  defaultConfig {
    applicationId = "com.fleet.charm.watchface"
    minSdk = 33
    targetSdk = 35
    versionCode = 1
    versionName = "1.0"
  }

  buildTypes {
    release {
      isMinifyEnabled = false
    }
  }
}
